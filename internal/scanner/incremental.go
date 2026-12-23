package scanner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"emby-go/internal/nfo"
	"emby-go/internal/regularfile"
	"emby-go/internal/store"
)

// ScanMode selects whether unchanged groups may reuse the committed baseline.
type ScanMode string

const (
	ScanModeFull        ScanMode = "full"
	ScanModeIncremental ScanMode = "incremental"
)

// scanFingerprintVersion invalidates every baseline when the interpretation of
// inputs changes: stacking rules, NFO precedence or snapshot fields.
const scanFingerprintVersion int64 = 6

var (
	// ErrScanIncomplete means the inventory could not be proven complete. No
	// missing-source reconciliation may run for such a result.
	ErrScanIncomplete = errors.New("scan incomplete: source read failed")
	// ErrInvalidScanMode is returned before any filesystem work.
	ErrInvalidScanMode = errors.New("invalid scan mode")
	// ErrReconcileBlocked protects an indexed library from a suddenly empty
	// inventory (missing mount). Only an explicit administrator confirmation
	// may remove all records.
	ErrReconcileBlocked = errors.New("scan cleanup blocked: library has indexed movies but the disk inventory is empty")
)

// ScanOptions controls one library inventory pass.
type ScanOptions struct {
	Mode              ScanMode
	AllowEmptyRemoval bool
	// Optional read-only mount identity; both fields must be supplied together.
	RootMarkerPath   string
	RootMarkerSHA256 string
}

type sourceSnapshot struct {
	Path    string `json:"path"`
	Role    string `json:"role"`
	Part    int    `json:"part,omitempty"`
	Size    int64  `json:"size"`
	MtimeNS int64  `json:"mtime_ns"`
	Digest  string `json:"sha256"`
}

type nfoSnapshot struct {
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Present bool   `json:"present"`
	Digest  string `json:"sha256,omitempty"`
}

type imageSnapshot struct {
	Source  string `json:"source"`
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Present bool   `json:"present"`
	Size    int64  `json:"size,omitempty"`
	MtimeNS int64  `json:"mtime_ns,omitempty"`
}

type groupSnapshot struct {
	Version     int64            `json:"version"`
	LibraryRoot string           `json:"library_root"`
	GroupKey    string           `json:"group_key"`
	Sources     []sourceSnapshot `json:"sources"`
	NFOs        []nfoSnapshot    `json:"nfos"`
	Images      []imageSnapshot  `json:"images"`
}

type memberInput struct {
	candidate candidate
	content   string
	size      int64
	mtimeNS   int64
	digest    string
}

type recordPlan struct {
	member      candidate
	parts       []candidate
	movie       store.Movie
	actors      []store.ActorRef
	validSource bool
	// metaUnreadable 表示侧车文件存在但解析失败。这类条目必须保留已索引的
	// 元数据，只跟随文件刷新派生列，原因写进 last_scrape_error。
	metaUnreadable bool
	metaError      string
}

type groupInputs struct {
	key                   string
	library               store.Library
	members               []memberInput
	stacked               bool
	versionGroup          bool
	versionDefaultInvalid bool
	versionUnplayable     bool
	versionBlocked        []store.ScanConflict
	versionNFOKind        string
	versionNFOPath        string
	versionNFOConflict    bool
	primary               int
	parts                 []int
	nfos                  map[string]nfoFileInput // key: "sidecar:"|shared:"|legacy:" path"
	records               []recordPlan
	images                []imageSnapshot
	snapshot              groupSnapshot
	probeSparseArtwork    bool
}

// ScanWithOptions enumerates the full disk inventory and, in incremental mode,
// skips groups whose fingerprint and index evidence still match. Missing-source
// reconciliation runs only after a provably complete inventory.
func ScanWithOptions(ctx context.Context, s *store.Store, lib store.Library, opts ScanOptions, onProgress func(Progress)) (Result, error) {
	mode := opts.Mode
	if mode == "" {
		mode = ScanModeFull
	}
	if mode != ScanModeFull && mode != ScanModeIncremental {
		return Result{}, ErrInvalidScanMode
	}
	result := Result{Mode: string(mode)}
	fail := func(err error) (Result, error) { result.Incomplete = true; return result, err }
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	roots := lib.Roots()
	rootInfos := make([]os.FileInfo, len(roots))
	for i, root := range roots {
		info, err := os.Stat(root)
		if err != nil {
			return fail(err)
		}
		if !info.IsDir() {
			return fail(fmt.Errorf("library root is not a directory: %s", root))
		}
		rootInfos[i] = info
	}
	health := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := s.Library(lib.ID)
		if err != nil {
			return err
		}
		if !store.SameLibraryRoots(current, lib) {
			return store.ErrScanLibraryChanged
		}
		for i, root := range roots {
			info, err := os.Stat(root)
			if err != nil {
				return err
			}
			if !info.IsDir() || !os.SameFile(rootInfos[i], info) {
				return fmt.Errorf("library root changed: %s", root)
			}
			if err := validateRootMarker(root, opts); err != nil {
				return err
			}
		}
		return nil
	}
	if err := health(); err != nil {
		return fail(err)
	}
	manualPaths, err := s.ManualSourcePaths(lib.ID)
	if err != nil {
		return fail(fmt.Errorf("manual sources: %w", err))
	}
	previousCount, err := s.LibraryMovieCount(lib.ID)
	if err != nil {
		return fail(fmt.Errorf("movie count: %w", err))
	}
	states, err := s.LoadScanGroups(lib.ID)
	if err != nil {
		return fail(fmt.Errorf("load groups: %w", err))
	}
	evidence, err := s.LoadScanIndexEvidence(lib.ID)
	if err != nil {
		return fail(fmt.Errorf("index evidence: %w", err))
	}
	artworkHints := make(map[string]int)
	groups, err := enumerateGroupsContext(ctx, lib, artworkHints)
	if err != nil {
		return fail(fmt.Errorf("enumerate: %w", err))
	}
	total := len(groups)
	result.GroupsTotal = total
	report := func(done int, current string) {
		if onProgress != nil {
			onProgress(Progress{LibraryID: lib.ID, LibraryName: lib.Name, Total: total, Done: done, Current: current, Result: result})
		}
	}
	report(0, "")

	keys := slices.Sorted(maps.Keys(groups))
	expected := make(map[string]int64)
	committedKeys := make([]string, 0, len(keys))
	complete := true
	for index, key := range keys {
		if ctxErr := ctx.Err(); ctxErr != nil {
			result.Incomplete = true
			return result, ctxErr
		}
		group := groups[key]
		versionCtx, versionCtxErr := versionGroupContextForScan(s, lib, key, group)
		if versionCtxErr != nil {
			return fail(versionCtxErr)
		}
		inputs, readErr := readGroupInputs(lib, key, group, artworkHints[filepath.Dir(group[0].path)] < sparseArtworkProbeLimit, versionCtx)
		if readErr != nil {
			result.Incomplete = true
			if errors.Is(readErr, ErrSourceTooLarge) || errors.Is(readErr, nfo.ErrTooLarge) || errors.Is(readErr, regularfile.ErrNotRegular) {
				// A skipped dependency leaves the entire CD group untouched.
				// Do not reconcile missing rows from this partial inventory.
				result.Skipped += len(group)
				slog.Warn("扫描跳过超限或非普通文件所在分组", "group", key, "error", readErr)
			} else {
				result.Failed++
				complete = false
			}
			result.GroupsDone = index + 1
			report(index+1, key)
			continue
		}
		if reason, conflicts, blocked := versionGroupBlock(inputs); blocked {
			if len(conflicts) > 0 {
				result.Conflicts = append(result.Conflicts, conflicts...)
			}
			result.Skipped += len(group)
			result.Incomplete = true
			slog.Warn("扫描跳过多版本分组", "group", key, "reason", reason)
			result.GroupsDone = index + 1
			report(index+1, key)
			continue
		}
		fingerprint, fpErr := inputs.fingerprint()
		if fpErr != nil {
			return result, fpErr
		}
		state, hasBaseline := states[key]
		previousFingerprint, baseline, _ := strings.Cut(state.Fingerprint, ":")
		unchanged := mode == ScanModeIncremental && hasBaseline && state.FingerprintVersion == scanFingerprintVersion &&
			previousFingerprint == fingerprint && scanEvidenceMatches(state, evidence)
		verify := inputs.stillMatches
		if unchanged {
			// This branch never commits a group. The fresh final inventory checks
			// membership for all unchanged groups together before any cleanup.
			verify = inputs.filesStillMatch
		}
		if matchErr := verify(); matchErr != nil {
			result.Incomplete = true
			if errors.Is(matchErr, ErrSourceTooLarge) || errors.Is(matchErr, nfo.ErrTooLarge) || errors.Is(matchErr, regularfile.ErrNotRegular) {
				result.Skipped += len(group)
				slog.Warn("扫描跳过超限或非普通文件所在分组", "group", key, "error", matchErr)
			} else {
				result.Failed++
				complete = false
			}
			result.GroupsDone = index + 1
			report(index+1, key)
			continue
		}
		if err := health(); err != nil {
			return fail(err)
		}
		if unchanged {
			for _, source := range state.Sources {
				if source.ExpectedMovieID > 0 {
					expected[source.Path] = source.ExpectedMovieID
				}
			}
			committedKeys = append(committedKeys, key)
			result.UnchangedGroups++
			result.GroupsDone = index + 1
			report(index+1, key)
			continue
		}
		built, buildErr := buildRecords(lib, inputs, manualPaths)
		if buildErr != nil {
			result.Failed++
			result.Incomplete = true
			complete = false
			result.GroupsDone = index + 1
			report(index+1, key)
			continue
		}
		if matchErr := inputs.stillMatches(); matchErr != nil {
			result.Incomplete = true
			if errors.Is(matchErr, ErrSourceTooLarge) || errors.Is(matchErr, nfo.ErrTooLarge) || errors.Is(matchErr, regularfile.ErrNotRegular) {
				result.Skipped += len(group)
				slog.Warn("扫描跳过超限或非普通文件所在分组", "group", key, "error", matchErr)
			} else {
				result.Failed++
				complete = false
			}
			result.GroupsDone = index + 1
			report(index+1, key)
			continue
		}
		movieEntries, sourceEntries, outcome := buildGroupCommit(inputs, built)
		if err := health(); err != nil {
			return fail(err)
		}
		source, materials, err := inputs.updateSignatures()
		if err != nil {
			return fail(err)
		}
		commit, commitErr := s.CommitScanGroupCheckedContext(ctx, lib, key, fingerprint+":"+source+":"+materials, scanFingerprintVersion, outcome, movieEntries, sourceEntries)
		if commitErr != nil {
			result.Incomplete = true
			return result, commitErr
		}
		committedKeys = append(committedKeys, key)
		// Count only records whose transaction committed. A failed group must not
		// inflate success/pending in the partial result returned to the caller.
		applyGroupCommit(&result, built, manualPaths, commit, false)
		oldSource, oldMaterials, comparable := strings.Cut(baseline, ":")
		comparable = comparable && state.FingerprintVersion == scanFingerprintVersion
		if !comparable || oldMaterials != materials {
			for _, image := range inputs.snapshot.Images {
				if image.Present {
					result.RefreshTags = append(result.RefreshTags, image.Path)
				}
			}
			for _, file := range inputs.snapshot.NFOs {
				if file.Present {
					result.RefreshTags = append(result.RefreshTags, file.Path)
				}
			}
		}
		switch {
		case comparable && oldSource != source:
			result.SourceUpdated += commit.Updated
		case comparable && oldMaterials != materials:
			result.MaterialsUpdated += commit.Updated
		default:
			result.UnknownUpdated += commit.Updated
		}
		maps.Copy(expected, commit.MovieIDs)
		result.GroupsDone = index + 1
		report(index+1, key)
	}
	if result.Failed > 0 || !complete {
		result.Incomplete = true
		return result, ErrScanIncomplete
	}
	if err := health(); err != nil {
		return fail(err)
	}
	if result.Incomplete {
		// Oversized/non-regular inputs were skipped with warnings, not read failures.
		return result, nil
	}
	finalGroups, err := enumerateGroupsContext(ctx, lib, nil)
	if err != nil {
		return fail(err)
	}
	if !sameInventory(groups, finalGroups) {
		return fail(ErrScanIncomplete)
	}
	if err := health(); err != nil {
		return fail(err)
	}
	if previousCount > 0 && total == 0 && !opts.AllowEmptyRemoval {
		result.Incomplete = true
		return result, ErrReconcileBlocked
	}
	reconcile, reconcileErr := s.ReconcileScanInventoryCheckedContext(ctx, lib, expected, committedKeys)
	if reconcileErr != nil {
		return fail(reconcileErr)
	}
	result.CleanupPerformed = true
	result.Deleted += reconcile.DeletedMovies
	result.IndexChanged = result.Added+result.Updated+result.Deleted > 0
	return result, nil
}

// Merge folds a per-library result into a multi-library total. Counters are
// additive; flags accumulate; mode keeps the first non-empty value.
func (r *Result) Merge(other Result) {
	if r.Mode == "" {
		r.Mode = other.Mode
	}
	r.Success += other.Success
	r.Pending += other.Pending
	r.Skipped += other.Skipped
	r.Failed += other.Failed
	r.GroupsTotal += other.GroupsTotal
	r.GroupsDone += other.GroupsDone
	r.UnchangedGroups += other.UnchangedGroups
	r.Added += other.Added
	r.AddedPending += other.AddedPending
	r.Updated += other.Updated
	r.SourceUpdated += other.SourceUpdated
	r.MaterialsUpdated += other.MaterialsUpdated
	r.UnknownUpdated += other.UnknownUpdated
	r.Deleted += other.Deleted
	r.IndexChanged = r.IndexChanged || other.IndexChanged
	r.CleanupPerformed = r.CleanupPerformed || other.CleanupPerformed
	r.Incomplete = r.Incomplete || other.Incomplete
	r.Conflicts = append(r.Conflicts, other.Conflicts...)
	r.IndexedSources = append(r.IndexedSources, other.IndexedSources...)
}

// artworkHints, when requested, counts media-only entries up to the probe
// limit. Other entries disable the hint. Only a fresh listing can prove absence.
func enumerateGroupsContext(ctx context.Context, lib store.Library, artworkHints map[string]int) (map[string][]candidate, error) {
	groups := make(map[string][]candidate)
	byDir := make(map[string][]candidate)
	for _, root := range lib.Roots() {
		err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if walkErr != nil {
				return walkErr
			}
			if path == root && !info.IsDir() {
				return errors.New("媒体库路径不是目录: " + root)
			}
			ext := filepath.Ext(path)
			isSTRM := strings.EqualFold(ext, ".strm")
			if artworkHints != nil && path != root {
				dir := filepath.Dir(path)
				if !isSTRM && !strings.EqualFold(ext, ".nfo") {
					artworkHints[dir] = sparseArtworkProbeLimit
				} else if artworkHints[dir] < sparseArtworkProbeLimit {
					artworkHints[dir]++
				}
			}
			if info.IsDir() || !isSTRM {
				return nil
			}
			item := scanCandidateForPath(path)
			item.info = info
			if item.part > 0 {
				groups[item.groupKey] = append(groups[item.groupKey], item)
				return nil
			}
			byDir[filepath.Dir(path)] = append(byDir[filepath.Dir(path)], item)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	for _, items := range byDir {
		sort.Slice(items, func(i, j int) bool { return items[i].path < items[j].path })
		assignVersionGroups(items)
		for _, item := range items {
			groups[item.groupKey] = append(groups[item.groupKey], item)
		}
	}
	return groups, nil
}

func hasValidRecord(records []recordPlan) bool {
	for _, record := range records {
		if record.validSource {
			return true
		}
	}
	return false
}

func scanEvidenceMatches(state store.ScanGroupState, evidence map[string]store.ScanMovieEvidence) bool {
	if strings.HasPrefix(state.GroupKey, versionGroupKeyPrefix) {
		// Only the group's primary row carries the group identity; protected
		// legacy rows on version paths remain independent movies.
		for _, source := range state.Sources {
			if source.ExpectedMovieID == 0 || source.Role != "primary" {
				continue
			}
			item, ok := evidence[source.Path]
			if !ok || item.VersionGroupKey != state.GroupKey {
				return false
			}
		}
	}
	primaryParts := make([]string, 0)
	for _, source := range state.Sources {
		if source.Role == "part" {
			primaryParts = append(primaryParts, source.Path)
		}
		if source.ExpectedMovieID == 0 {
			if _, exists := evidence[source.Path]; exists {
				return false
			}
			continue // skipped sources and ordinary parts must not own movie rows
		}
		item, ok := evidence[source.Path]
		if !ok || item.ID != source.ExpectedMovieID {
			return false
		}
	}
	// A group whose every source is a dependency (invalid protocol) scores no
	// movie evidence; require that no indexed row exists for those paths.
	if len(state.Sources) > 0 && allSourcesWithoutMovies(state.Sources) {
		for _, source := range state.Sources {
			if _, ok := evidence[source.Path]; ok {
				return false
			}
		}
	}
	for _, source := range state.Sources {
		if source.Role == "part" {
			continue
		}
		wantParts := []string(nil)
		if source.Role == "primary" {
			wantParts = primaryParts
		}
		if item, ok := evidence[source.Path]; ok && !sameStringSet(item.AdditionalParts, wantParts) {
			return false
		}
	}
	return true
}

func allSourcesWithoutMovies(sources []store.ScanGroupSource) bool {
	for _, source := range sources {
		if source.ExpectedMovieID > 0 {
			return false
		}
	}
	return true
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	left := append([]string(nil), a...)
	right := append([]string(nil), b...)
	sort.Strings(left)
	sort.Strings(right)
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func versionAnchorPath(dir string) string {
	dir = filepath.Clean(dir)
	return filepath.Join(dir, filepath.Base(dir)+".strm")
}

func chooseVersionPrimary(members []memberInput, ctx store.VersionGroupContext) (int, bool, bool, []store.ScanConflict) {
	if ctx.HasExisting && ctx.ExistingDefault != "" {
		for i, member := range members {
			if member.candidate.path == ctx.ExistingDefault {
				if !ValidHTTP(member.content) {
					return i, true, false, nil
				}
				return i, false, false, nil
			}
		}
	}
	best, bestRank := -1, 0
	var blocked []store.ScanConflict
	for i, member := range members {
		if !ValidHTTP(member.content) {
			continue
		}
		if ctx.HasExisting && ctx.ExistingDefault != "" && ctx.Protected[member.candidate.path] {
			blocked = append(blocked, store.ScanConflict{Path: member.candidate.path, Reason: "旧索引受保护，保留原默认源"})
			continue
		}
		rank := 4
		if member.candidate.anchor {
			rank = 0
		} else {
			switch member.candidate.versionMark {
			case "C":
				rank = 1
			case "UC":
				rank = 2
			case "U":
				rank = 3
			}
		}
		if best < 0 || rank < bestRank {
			best, bestRank = i, rank
		}
	}
	if best >= 0 {
		return best, false, false, blocked
	}
	return 0, false, true, blocked
}

func versionTagsForMembers(members []memberInput) []string {
	seen := make(map[string]bool, 3)
	for _, member := range members {
		if member.candidate.versionMark != "" && ValidHTTP(member.content) {
			seen[member.candidate.versionMark] = true
		}
	}
	var tags []string
	for _, mark := range []string{"C", "UC", "U"} {
		if seen[mark] {
			tags = append(tags, versionMarkLabel(mark))
		}
	}
	return tags
}

func versionGroupContextForScan(s *store.Store, lib store.Library, key string, group []candidate) (store.VersionGroupContext, error) {
	if !strings.HasPrefix(key, versionGroupKeyPrefix) {
		return store.VersionGroupContext{}, nil
	}
	paths := make([]string, 0, len(group))
	anchorPath := ""
	for _, item := range group {
		paths = append(paths, item.path)
		if item.anchor {
			anchorPath = item.path
		}
	}
	if anchorPath == "" && len(group) > 0 {
		anchorPath = versionAnchorPath(filepath.Dir(group[0].path))
	}
	return s.VersionGroupContext(lib.ID, key, paths, anchorPath)
}

// versionGroupBlock reports reasons a version group must stay untouched.
func versionGroupBlock(inputs *groupInputs) (string, []store.ScanConflict, bool) {
	if !inputs.versionGroup {
		return "", nil, false
	}
	switch {
	case inputs.versionDefaultInvalid:
		return "现有默认多版本源不可播放，保留原分组", nil, true
	case len(inputs.versionBlocked) > 0:
		return "多版本默认源与受保护旧索引冲突", inputs.versionBlocked, true
	case inputs.versionUnplayable:
		return "多版本分组没有可播放源", nil, true
	case inputs.versionNFOConflict:
		conflicts := make([]store.ScanConflict, 0, len(inputs.nfos))
		for key, file := range inputs.nfos {
			if strings.HasPrefix(key, "legacy:") && file.present {
				conflicts = append(conflicts, store.ScanConflict{Path: file.path, Reason: "共享 NFO 缺失，旧版版本 NFO 冲突"})
			}
		}
		slices.SortFunc(conflicts, func(a, b store.ScanConflict) int {
			return strings.Compare(a.Path, b.Path)
		})
		return "共享 NFO 缺失且存在多份旧版版本 NFO", conflicts, true
	}
	return "", nil, false
}

func readGroupInputs(lib store.Library, key string, group []candidate, probeSparseArtwork bool, versionCtx store.VersionGroupContext) (*groupInputs, error) {
	sorted := append([]candidate(nil), group...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].part != sorted[j].part {
			return sorted[i].part < sorted[j].part
		}
		return sorted[i].path < sorted[j].path
	})
	inputs := &groupInputs{key: key, library: lib, nfos: make(map[string]nfoFileInput), probeSparseArtwork: probeSparseArtwork}
	for _, item := range sorted {
		member, err := readMemberInput(item)
		if err != nil {
			return nil, err
		}
		inputs.members = append(inputs.members, member)
	}
	versionGroup := strings.HasPrefix(key, versionGroupKeyPrefix)
	if !versionGroup {
		for _, item := range sorted {
			if item.versionName != "" {
				versionGroup = true
				break
			}
		}
	}
	primary, parts, ok := stackedGroup(sorted)
	switch {
	case versionGroup:
		inputs.versionGroup = true
		primaryIndex, invalid, unplayable, blocked := chooseVersionPrimary(inputs.members, versionCtx)
		inputs.versionDefaultInvalid = invalid
		inputs.versionUnplayable = unplayable
		inputs.versionBlocked = blocked
		if !invalid && !unplayable {
			inputs.primary = primaryIndex
			inputs.records = []recordPlan{{member: inputs.members[inputs.primary].candidate}}
		}
	case ok:
		inputs.stacked = true
		for i, member := range inputs.members {
			if member.candidate.path == primary.path {
				inputs.primary = i
			}
		}
		for _, part := range parts {
			for i, member := range inputs.members {
				if member.candidate.path == part.path {
					inputs.parts = append(inputs.parts, i)
				}
			}
		}
		record := recordPlan{member: inputs.members[inputs.primary].candidate}
		for _, partIndex := range inputs.parts {
			record.parts = append(record.parts, inputs.members[partIndex].candidate)
		}
		inputs.records = []recordPlan{record}
	default:
		for _, member := range inputs.members {
			inputs.records = append(inputs.records, recordPlan{member: member.candidate})
		}
	}
	if inputs.versionGroup && len(inputs.records) > 0 {
		shared := nfo.SharedVersionNFOPath(inputs.records[0].member.path)
		sharedInput, err := readNFOFile(shared)
		if err != nil {
			return nil, err
		}
		inputs.nfos["shared:"+shared] = sharedInput
		var legacyPresent []nfoFileInput
		for _, member := range inputs.members {
			if member.candidate.anchor {
				continue
			}
			legacy := nfo.SidecarPath(member.candidate.path, false)
			if legacy == shared {
				continue
			}
			legacyInput, err := readNFOFile(legacy)
			if err != nil {
				return nil, err
			}
			inputs.nfos["legacy:"+legacy] = legacyInput
			if legacyInput.present {
				legacyPresent = append(legacyPresent, legacyInput)
			}
		}
		switch {
		case sharedInput.present:
			inputs.versionNFOKind = "shared"
			inputs.versionNFOPath = shared
		case len(legacyPresent) == 1:
			inputs.versionNFOKind = "legacy"
			inputs.versionNFOPath = legacyPresent[0].path
		case len(legacyPresent) > 1:
			inputs.versionNFOConflict = true
		}
	}
	for i := range inputs.records {
		record := &inputs.records[i]
		if !inputs.versionGroup {
			sidecar := nfo.SidecarPath(record.member.path, false)
			shared := nfo.SidecarPath(record.member.path, true)
			sidecarInput, err := readNFOFile(sidecar)
			if err != nil {
				return nil, err
			}
			inputs.nfos["sidecar:"+sidecar] = sidecarInput
			if len(record.parts) > 0 {
				sharedInput, err := readNFOFile(shared)
				if err != nil {
					return nil, err
				}
				inputs.nfos["shared:"+shared] = sharedInput
			}
		}
		record.movie = store.Movie{LibraryID: lib.ID, SourcePath: record.member.path, OutputDir: filepath.Dir(record.member.path), Status: "pending", AdditionalParts: partPaths(record.parts)}
		images, err := snapshotImages(record.movie.OutputDir, record.movie.SourcePath, inputs.probeSparseArtwork)
		if err != nil {
			return nil, err
		}
		inputs.images = append(inputs.images, images...)

	}
	return inputs, nil
}

func partPaths(parts []candidate) []string {
	if len(parts) == 0 {
		return nil
	}
	paths := make([]string, 0, len(parts))
	for _, part := range parts {
		paths = append(paths, part.path)
	}
	return paths
}

type nfoFileInput struct {
	path     string
	present  bool
	missing  bool
	digest   string
	data     []byte
	meta     nfo.MovieMeta
	parseErr error
}

func readNFOFile(path string) (nfoFileInput, error) {
	for range 2 {
		before, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nfoFileInput{path: path, missing: true}, nil
		}
		if err != nil {
			return nfoFileInput{}, err
		}
		data, err := nfo.ReadFile(path)
		if err != nil {
			return nfoFileInput{}, err
		}
		after, err := os.Stat(path)
		if err != nil {
			return nfoFileInput{}, err
		}
		if !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
			continue
		}
		sum := sha256.Sum256(data)
		return nfoFileInput{path: path, present: true, digest: hex.EncodeToString(sum[:]), data: data}, nil
	}
	return nfoFileInput{}, fmt.Errorf("NFO changed during read: %s", path)
}

func sameInventory(a, b map[string][]candidate) bool {
	if len(a) != len(b) {
		return false
	}
	for key, group := range a {
		other, ok := b[key]
		if !ok || len(group) != len(other) {
			return false
		}
		paths := make(map[string]bool, len(group))
		for _, item := range group {
			paths[item.path] = true
		}
		for _, item := range other {
			if !paths[item.path] {
				return false
			}
		}
	}
	return true
}

func (n nfoFileInput) missingOrInvalid() bool { return !n.present || n.parseErr != nil }

// snapshotImages mirrors imageutil's ordered selection, but does not hide I/O errors.
func snapshotImages(dir, sourcePath string, probeSparseArtwork bool) ([]imageSnapshot, error) {
	if probeSparseArtwork && onlyMediaSidecars(dir) {
		return []imageSnapshot{
			{Source: sourcePath, Kind: "poster"},
			{Source: sourcePath, Kind: "backdrop"},
			{Source: sourcePath, Kind: "landscape"},
		}, nil
	}
	var result []imageSnapshot
	for _, kind := range []string{"poster", "backdrop", "landscape"} {
		if kind == "poster" && sourcePath != "" {
			path := filepath.Join(dir, filepath.Base(sourcePath)+".poster.jpg")
			info, err := os.Lstat(path)
			if err == nil && info.Mode().IsRegular() {
				result = append(result, imageSnapshot{Source: sourcePath, Kind: kind, Path: path, Present: true, Size: info.Size(), MtimeNS: info.ModTime().UnixNano()})
				continue
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
		stems := []string{kind}
		if kind == "poster" {
			stems = []string{"poster", "folder", "cover", "default"}
		}
		if kind == "backdrop" {
			stems = []string{"fanart"}
		}
		entry := imageSnapshot{Source: sourcePath, Kind: kind}
		for _, stem := range stems {
			for _, ext := range []string{".webp", ".jpg", ".jpeg", ".png", ".JPG", ".JPEG", ".PNG", ".WebP", ".WEBP"} {
				path := filepath.Join(dir, stem+ext)
				info, err := os.Stat(path)
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					return nil, err
				}
				entry = imageSnapshot{Source: sourcePath, Kind: kind, Path: path, Present: true, Size: info.Size(), MtimeNS: info.ModTime().UnixNano()}
				break
			}
			if entry.Present {
				break
			}
		}
		result = append(result, entry)
	}
	extra, err := extraBackdropSnapshots(dir, sourcePath)
	if err != nil {
		return nil, err
	}
	return append(result, extra...), nil
}

func (inputs *groupInputs) fingerprint() (string, error) {
	libraryRoot := filepath.Clean(inputs.library.Path)
	if len(inputs.members) > 0 {
		if root, ok := inputs.library.RootForPath(inputs.members[0].candidate.path); ok {
			libraryRoot = filepath.Clean(root)
		}
	}
	snapshot := groupSnapshot{Version: scanFingerprintVersion, LibraryRoot: libraryRoot, GroupKey: inputs.key}
	for _, member := range inputs.members {
		role := "standalone"
		switch {
		case inputs.stacked:
			role = "part"
			if member.candidate.path == inputs.members[inputs.primary].candidate.path {
				role = "primary"
			}
		case inputs.versionGroup:
			if member.candidate.path == inputs.members[inputs.primary].candidate.path {
				role = "primary"
			} else {
				role = "version"
			}
		}
		snapshot.Sources = append(snapshot.Sources, sourceSnapshot{Path: member.candidate.path, Role: role, Part: member.candidate.part, Size: member.size, MtimeNS: member.mtimeNS, Digest: member.digest})
	}
	sort.Slice(snapshot.Sources, func(i, j int) bool { return snapshot.Sources[i].Path < snapshot.Sources[j].Path })
	seenNFO := make(map[string]bool)
	for key, file := range inputs.nfos {
		kind, _, _ := strings.Cut(key, ":")
		if seenNFO[kind+file.path] {
			continue
		}
		seenNFO[kind+file.path] = true
		snapshot.NFOs = append(snapshot.NFOs, nfoSnapshot{Kind: kind, Path: file.path, Present: file.present, Digest: file.digest})
	}
	sort.Slice(snapshot.NFOs, func(i, j int) bool {
		if snapshot.NFOs[i].Path != snapshot.NFOs[j].Path {
			return snapshot.NFOs[i].Path < snapshot.NFOs[j].Path
		}
		return snapshot.NFOs[i].Kind < snapshot.NFOs[j].Kind
	})
	seenImage := make(map[string]bool)
	for _, image := range inputs.images {
		if seenImage[image.Source+"\x00"+image.Kind+"\x00"+image.Path] {
			continue
		}
		seenImage[image.Source+"\x00"+image.Kind+"\x00"+image.Path] = true
		snapshot.Images = append(snapshot.Images, image)
	}
	sort.Slice(snapshot.Images, func(i, j int) bool {
		if snapshot.Images[i].Source != snapshot.Images[j].Source {
			return snapshot.Images[i].Source < snapshot.Images[j].Source
		}
		if snapshot.Images[i].Kind != snapshot.Images[j].Kind {
			return snapshot.Images[i].Kind < snapshot.Images[j].Kind
		}
		return snapshot.Images[i].Path < snapshot.Images[j].Path
	})
	inputs.snapshot = snapshot
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// updateSignatures classifies committed groups without replacing their full
// fingerprint (which includes every STRM byte and remains the skip criterion).
func (inputs *groupInputs) updateSignatures() (string, string, error) {
	snapshot := inputs.snapshot
	sources := sha256.New()
	members := make(map[string]string, len(inputs.members))
	for _, member := range inputs.members {
		members[member.candidate.path] = member.content
	}
	for _, source := range snapshot.Sources {
		_, _ = fmt.Fprintf(sources, "%q %q %d %q\n", source.Path, source.Role, source.Part, members[source.Path])
	}
	materials, err := json.Marshal(struct {
		NFOs   []nfoSnapshot
		Images []imageSnapshot
	}{snapshot.NFOs, snapshot.Images})
	if err != nil {
		return "", "", err
	}
	return hex.EncodeToString(sources.Sum(nil)), fmt.Sprintf("%x", sha256.Sum256(materials)), nil
}

// filesStillMatch preserves bounded-read errors so callers can distinguish an
// oversized dependency from an ordinary concurrent filesystem change.
func (inputs *groupInputs) filesStillMatch() error {
	for _, member := range inputs.members {
		current, err := readMemberInput(member.candidate)
		if err != nil {
			return err
		}
		if current.size != member.size || current.mtimeNS != member.mtimeNS || current.digest != member.digest {
			return ErrScanIncomplete
		}
	}
	for _, file := range inputs.nfos {
		data, err := nfo.ReadFile(file.path)
		if !file.present && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !file.present {
			return ErrScanIncomplete
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != file.digest {
			return ErrScanIncomplete
		}
	}
	for _, record := range inputs.records {
		images, err := snapshotImages(record.movie.OutputDir, record.movie.SourcePath, inputs.probeSparseArtwork)
		if err != nil {
			return err
		}
		originalCount := 0
		for _, image := range inputs.images {
			if image.Source == record.movie.SourcePath {
				originalCount++
			}
		}
		if len(images) != originalCount {
			return ErrScanIncomplete
		}
		for _, image := range images {
			found := slices.Contains(inputs.images, image)
			if !found {
				return ErrScanIncomplete
			}
		}
	}
	return nil
}

func (inputs *groupInputs) stillMatches() error {
	if err := inputs.filesStillMatch(); err != nil {
		return err
	}
	// A version group must still detect added or removed sibling members here.
	if inputs.versionGroup {
		if inputs.primary >= len(inputs.members) {
			return ErrScanIncomplete
		}
		current, err := collectGroup(inputs.members[inputs.primary].candidate)
		if err != nil {
			return err
		}
		currentPaths := make([]string, 0, len(current))
		for _, item := range current {
			currentPaths = append(currentPaths, item.path)
		}
		memberPaths := make([]string, 0, len(inputs.members))
		for _, member := range inputs.members {
			memberPaths = append(memberPaths, member.candidate.path)
		}
		if !sameStringSet(currentPaths, memberPaths) {
			return ErrScanIncomplete
		}
		return nil
	}
	// A group that may commit must still detect new or removed CD members here.
	if len(inputs.members) > 0 && inputs.members[0].candidate.part > 0 {
		target := inputs.members[0].candidate
		entries, err := os.ReadDir(filepath.Dir(target.path))
		if err != nil {
			return err
		}
		var current []candidate
		for _, entry := range entries {
			if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".strm") {
				continue
			}
			base := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
			match := cdPartPattern.FindStringSubmatch(base)
			if match == nil || !strings.EqualFold(match[1], target.base) {
				continue
			}
			if _, err := entry.Info(); err != nil {
				return err
			}
			current = append(current, candidate{path: filepath.Join(filepath.Dir(target.path), entry.Name())})
		}
		if len(current) != len(inputs.members) {
			return ErrScanIncomplete
		}
		for _, item := range current {
			found := false
			for _, member := range inputs.members {
				if member.candidate.path == item.path {
					found = true
					break
				}
			}
			if !found {
				return ErrScanIncomplete
			}
		}
	}
	return nil
}

func buildRecords(lib store.Library, inputs *groupInputs, manualPaths map[string]bool) ([]recordPlan, error) {
	if len(inputs.records) == 0 {
		return nil, fmt.Errorf("empty group %s", inputs.key)
	}
	for i := range inputs.records {
		record := &inputs.records[i]
		var member memberInput
		for _, candidate := range inputs.members {
			if candidate.candidate.path == record.member.path {
				member = candidate
				break
			}
		}
		if member.candidate.path == "" {
			return nil, fmt.Errorf("source vanished from group %s", inputs.key)
		}
		record.validSource = ValidHTTP(member.content)
		if inputs.versionGroup {
			defaultPath := inputs.members[inputs.primary].candidate.path
			record.movie.VersionGroupKey = inputs.key
			record.movie.VersionTags = versionTagsForMembers(inputs.members)
			for _, candidate := range inputs.members {
				if !ValidHTTP(candidate.content) || candidate.candidate.path == defaultPath {
					continue
				}
				if record.validSource {
					record.movie.AlternateVersions = append(record.movie.AlternateVersions, store.AlternateVersion{
						Name:      candidate.candidate.versionName,
						Path:      candidate.candidate.path,
						Container: containerForSource(candidate.content),
					})
				}
			}
			sort.Slice(record.movie.AlternateVersions, func(i, j int) bool {
				if record.movie.AlternateVersions[i].Name != record.movie.AlternateVersions[j].Name {
					return record.movie.AlternateVersions[i].Name < record.movie.AlternateVersions[j].Name
				}
				return record.movie.AlternateVersions[i].Path < record.movie.AlternateVersions[j].Path
			})
		}
		if !record.validSource {
			continue
		}
		var selected nfoFileInput
		if inputs.versionGroup {
			switch inputs.versionNFOKind {
			case "shared":
				selected = inputs.nfos["shared:"+inputs.versionNFOPath]
			case "legacy":
				selected = inputs.nfos["legacy:"+inputs.versionNFOPath]
			}
		} else {
			selected = inputs.nfos["sidecar:"+nfo.SidecarPath(record.member.path, false)]
		}
		if selected.present {
			selected.meta, selected.parseErr = nfo.ReadBytes(selected.data)
		}
		// 记住「文件在但读不出来」的候选：换用共享 NFO 成功后才清掉这个标记。
		unreadablePath, unreadableErr := "", error(nil)
		if selected.present && selected.parseErr != nil {
			unreadablePath, unreadableErr = selected.path, selected.parseErr
		}
		if !inputs.versionGroup && selected.missingOrInvalid() && len(record.parts) > 0 {
			selected = inputs.nfos["shared:"+nfo.SidecarPath(record.member.path, true)]
			if selected.present {
				selected.meta, selected.parseErr = nfo.ReadBytes(selected.data)
			}
			if selected.present && selected.parseErr == nil {
				unreadablePath, unreadableErr = "", nil
			} else if selected.present {
				unreadablePath, unreadableErr = selected.path, selected.parseErr
			}
		}
		if inputs.versionGroup {
			switch inputs.versionNFOKind {
			case "shared":
				record.movie.NFOPath = inputs.versionNFOPath
				record.movie.VersionNFOPath = ""
			case "legacy":
				record.movie.NFOPath = ""
				record.movie.VersionNFOPath = inputs.versionNFOPath
			}
		}
		if unreadablePath != "" {
			// 侧车存在但读不出内容：保留上一版元数据，别让空构建清空索引。
			record.metaUnreadable = true
			record.metaError = nfoNote(unreadablePath, unreadableErr)
		}
		if selected.present && selected.parseErr == nil {
			applyMeta(&record.movie, selected.meta, selected.path, member.content, member.digest)
			for _, actor := range selected.meta.Actors {
				record.actors = append(record.actors, store.ActorRef{Name: actor.Name, AvatarURL: strings.TrimSpace(actor.Thumb)})
			}
		}
		// Primary artwork is independent of metadata. Match the record rather
		// than assigning the final sibling's private poster to every movie.
		applyArtworkSnapshots(&record.movie, inputs.images)
		setSource(&record.movie, member.content)
		if record.movie.Status == "" {
			record.movie.Status = "pending"
		}
		if manualPaths[record.member.path] && record.movie.Status == "success" {
			record.movie.Status = "manual"
		}
	}
	return inputs.records, nil
}

func applyArtworkSnapshots(movie *store.Movie, images []imageSnapshot) {
	movie.ExtraBackdrops = nil
	for _, image := range images {
		if image.Source != movie.SourcePath {
			continue
		}
		switch image.Kind {
		case "poster":
			movie.PosterPath = image.Path
		case "backdrop":
			movie.BackdropPath = image.Path
		case "landscape":
			movie.LandscapePath = image.Path
		case "extra_backdrop":
			movie.ExtraBackdrops = append(movie.ExtraBackdrops, image.Path)
		}
	}
}

func readMemberInput(item candidate) (memberInput, error) {
	var lastErr error
	for range 2 {
		before, err := os.Stat(item.path)
		if err != nil {
			return memberInput{}, err
		}
		data, err := readSourceFile(item.path)
		if err != nil {
			return memberInput{}, err
		}
		after, err := os.Stat(item.path)
		if err != nil {
			return memberInput{}, err
		}
		if !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
			lastErr = fmt.Errorf("source changed during read: %s", item.path)
			continue
		}
		line := firstLine(string(data))
		if line == "" && !strings.Contains(string(data), "\n") {
			return memberInput{}, fmt.Errorf("empty source file: %s", item.path)
		}
		sum := sha256.Sum256(data)
		return memberInput{candidate: item, content: line, size: after.Size(), mtimeNS: after.ModTime().UnixNano(), digest: hex.EncodeToString(sum[:])}, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("unstable source file: %s", item.path)
	}
	return memberInput{}, lastErr
}

func firstLine(text string) string {
	if index := strings.IndexByte(text, '\n'); index >= 0 {
		text = text[:index]
	}
	return strings.TrimSpace(text)
}

func memberFor(inputs *groupInputs, path string) memberInput {
	for _, member := range inputs.members {
		if member.candidate.path == path {
			return member
		}
	}
	return memberInput{}
}

// scanSingleGroup rebuilds one group with the same rules as a library scan:
// version grouping, CD stacking, NFO fallback, baseline evidence and version
// columns all commit through the group transaction. It skips reconciliation.
// buildGroupCommit turns one group's built records into the rows the store
// commits. Record every member, including stacked parts and skipped
// dependencies: evidence checks compare the primary's additional_parts
// against this list.
func buildGroupCommit(inputs *groupInputs, built []recordPlan) ([]store.ScanGroupMovie, []store.ScanGroupSource, string) {
	movieEntries := make([]store.ScanGroupMovie, 0, len(built))
	sourceEntries := make([]store.ScanGroupSource, 0, len(inputs.members))
	outcome := "skipped"
	primaryPath := ""
	if inputs.stacked || inputs.versionGroup {
		primaryPath = inputs.members[inputs.primary].candidate.path
	}
	for _, member := range inputs.members {
		source := store.ScanGroupSource{Path: member.candidate.path, Role: "standalone"}
		switch {
		case inputs.stacked:
			if member.candidate.path == primaryPath {
				source.Role = "primary"
			} else {
				source.Role = "part"
			}
		case inputs.versionGroup:
			if member.candidate.path == primaryPath {
				source.Role = "primary"
			} else {
				source.Role = "version"
			}
		}
		sourceEntries = append(sourceEntries, source)
	}
	for _, record := range built {
		if !record.validSource {
			continue
		}
		member := memberFor(inputs, record.member.path)
		movieEntries = append(movieEntries, store.ScanGroupMovie{Movie: record.movie, Size: member.size, Mtime: time.Unix(0, member.mtimeNS), Actors: record.actors,
			KeepIndexedMetadata: record.metaUnreadable, MetadataError: record.metaError})
		if record.movie.Status == "success" {
			outcome = "success"
		} else if outcome != "success" {
			outcome = "pending"
		}
	}
	return movieEntries, sourceEntries, outcome
}

// applyGroupCommit counts only records whose group transaction committed.
// indexSources is set by single-file reindexing to report refreshed NFO paths.
func applyGroupCommit(result *Result, built []recordPlan, manualPaths map[string]bool, commit store.ScanGroupCommitResult, indexSources bool) {
	for _, conflict := range commit.Conflicts {
		slog.Warn("扫描发现旧索引冲突，已保留原数据", "path", conflict.Path, "reason", conflict.Reason)
	}
	result.Conflicts = append(result.Conflicts, commit.Conflicts...)
	for _, record := range built {
		switch {
		case manualPaths[record.member.path] && commit.MovieIDs[record.member.path] > 0:
			result.Success++
		case !record.validSource:
			result.Skipped++
		case record.metaUnreadable:
			result.UnreadableNFO++
		case record.movie.Status == "success" || record.movie.Status == "manual":
			result.Success++
		default:
			result.Pending++
		}
		if indexSources && record.validSource && !record.metaUnreadable && commit.MovieIDs[record.member.path] > 0 &&
			(record.movie.Status == "success" || record.movie.Status == "manual") {
			result.IndexedSources = append(result.IndexedSources, record.member.path)
		}
	}
	result.Added += commit.Added
	result.AddedMissingNFOIDs = append(result.AddedMissingNFOIDs, commit.AddedMissingNFOIDs...)
	result.AddedPending += commit.AddedPending
	result.Updated += commit.Updated
	result.Deleted += commit.Deleted
	result.IndexChanged = result.Added+result.Updated+result.Deleted > 0
}

func scanSingleGroup(ctx context.Context, s *store.Store, lib store.Library, key string, group []candidate, manualPaths map[string]bool, nonDestructive bool) (Result, error) {
	var result Result
	versionCtx, err := versionGroupContextForScan(s, lib, key, group)
	if err != nil {
		return result, err
	}
	inputs, err := readGroupInputs(lib, key, group, false, versionCtx)
	if err != nil {
		if errors.Is(err, ErrSourceTooLarge) || errors.Is(err, nfo.ErrTooLarge) || errors.Is(err, regularfile.ErrNotRegular) {
			result.Skipped += len(group)
			result.Incomplete = true
			slog.Warn("重扫跳过超限或非普通文件所在分组", "group", key, "error", err)
			return result, nil
		}
		return result, err
	}
	if reason, conflicts, blocked := versionGroupBlock(inputs); blocked {
		if len(conflicts) > 0 {
			result.Conflicts = append(result.Conflicts, conflicts...)
		}
		result.Skipped += len(group)
		result.Incomplete = true
		slog.Warn("重扫跳过多版本分组", "group", key, "reason", reason)
		return result, nil
	}
	built, err := buildRecords(lib, inputs, manualPaths)
	if err != nil {
		return result, err
	}
	validRecords := 0
	for _, record := range built {
		if record.validSource {
			validRecords++
		}
	}
	if validRecords == 0 && nonDestructive {
		for _, record := range built {
			if !record.validSource {
				result.Skipped++
			}
		}
		return result, nil
	}
	if err := inputs.stillMatches(); err != nil {
		if errors.Is(err, ErrSourceTooLarge) || errors.Is(err, nfo.ErrTooLarge) || errors.Is(err, regularfile.ErrNotRegular) {
			result.Skipped += len(group)
			result.Incomplete = true
			slog.Warn("重扫跳过超限或非普通文件所在分组", "group", key, "error", err)
			return result, nil
		}
		return result, err
	}
	movieEntries, sourceEntries, outcome := buildGroupCommit(inputs, built)
	fingerprint, err := inputs.fingerprint()
	if err != nil {
		return result, err
	}
	source, materials, err := inputs.updateSignatures()
	if err != nil {
		return result, err
	}
	commit, err := s.CommitScanGroupCheckedContext(ctx, lib, key, fingerprint+":"+source+":"+materials, scanFingerprintVersion, outcome, movieEntries, sourceEntries)
	if err != nil {
		return result, err
	}
	applyGroupCommit(&result, built, manualPaths, commit, true)
	return finishIndexScan(result)
}
