package scanner

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"emby-go/internal/nfo"
	"emby-go/internal/store"
)

// ScrapeWrite identifies a movie whose NFO or artwork actually reached disk.
// An empty NFOPath means only artwork was written.
type ScrapeWrite struct {
	MovieID    int64
	LibraryID  int64
	SourcePath string
	NFOPath    string
}

// RefreshScrapeWrites refreshes existing rows only, one transaction per affected
// group. The caller holds the NFO gate. This is not a filesystem inventory:
// membership and missing-source reconciliation are left to ordinary scans.
func RefreshScrapeWrites(ctx context.Context, s *store.Store, writes []ScrapeWrite) (int, error) {
	type groupKey struct {
		library int64
		path    string
	}
	groups := make(map[groupKey][]ScrapeWrite)
	var order []groupKey
	for _, write := range writes {
		key := groupKey{write.LibraryID, scanCandidateForPath(write.SourcePath).groupKey}
		if len(groups[key]) == 0 {
			order = append(order, key)
		}
		groups[key] = append(groups[key], write)
	}

	libraries := make(map[int64]store.Library)
	var refreshed int
	var firstErr error
	var failed int
	for _, key := range order {
		if err := ctx.Err(); err != nil {
			return refreshed, errors.Join(firstErr, err)
		}
		lib, ok := libraries[key.library]
		if !ok {
			var err error
			lib, err = s.Library(key.library)
			if err != nil {
				failed++
				if firstErr == nil {
					firstErr = fmt.Errorf("library %d: %w", key.library, err)
				}
				continue
			}
			libraries[key.library] = lib
		}
		if err := refreshScrapeGroup(ctx, s, lib, groups[key]); err != nil {
			failed++
			if firstErr == nil {
				firstErr = fmt.Errorf("group %s: %w", key.path, err)
			}
			continue
		}
		refreshed++
	}
	if firstErr != nil {
		return refreshed, fmt.Errorf("%d 组索引刷新未确认，首个错误: %w", failed, firstErr)
	}
	return refreshed, nil
}

func refreshScrapeGroup(ctx context.Context, s *store.Store, lib store.Library, writes []ScrapeWrite) error {
	inputs := groupInputs{nfos: make(map[string]nfoFileInput)}
	updates := make([]store.ScrapeIndexUpdate, 0, len(writes))
	for _, write := range writes {
		if err := ctx.Err(); err != nil {
			return err
		}
		movie, err := s.Movie(write.MovieID)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(lib.Path, write.SourcePath)
		if err != nil || !filepath.IsLocal(rel) || movie.LibraryID != lib.ID || movie.SourcePath != write.SourcePath {
			return store.ErrScanInventoryChanged
		}
		member, err := readMemberInput(candidate{path: movie.SourcePath})
		if err != nil {
			return err
		}
		if !ValidHTTP(member.content) {
			return fmt.Errorf("source is not HTTP(S): %s", movie.SourcePath)
		}
		inputs.members = append(inputs.members, member)
		update := store.ScrapeIndexUpdate{Movie: movie, Size: member.size, Mtime: time.Unix(0, member.mtimeNS), MetadataWritten: write.NFOPath != ""}
		if update.MetadataWritten {
			file, ok := inputs.nfos[write.NFOPath]
			if !ok {
				file, err = readNFOFile(write.NFOPath)
				if err != nil {
					return err
				}
				if !file.present {
					return fmt.Errorf("saved NFO is missing: %s", write.NFOPath)
				}
				file.meta, err = nfo.ReadBytes(file.data)
				if err != nil {
					return fmt.Errorf("parse %s: %w", write.NFOPath, err)
				}
				inputs.nfos[write.NFOPath] = file
			}
			applyMeta(&update.Movie, file.meta, write.NFOPath, member.content, member.digest)
			setSource(&update.Movie, member.content)
			for _, actor := range file.meta.Actors {
				update.Actors = append(update.Actors, store.ActorRef{Name: actor.Name, AvatarURL: strings.TrimSpace(actor.Thumb)})
			}
		}
		update.Movie.OutputDir = filepath.Dir(movie.SourcePath)
		images, err := snapshotImages(update.Movie.OutputDir, movie.SourcePath, false)
		if err != nil {
			return err
		}
		applyArtworkSnapshots(&update.Movie, images)
		inputs.images = append(inputs.images, images...)
		inputs.records = append(inputs.records, recordPlan{movie: update.Movie})
		updates = append(updates, update)
	}
	// Recheck only the inputs we projected, not neighboring files or CD membership.
	if err := inputs.filesStillMatch(); err != nil {
		return err
	}
	return s.CommitScrapeRefresh(ctx, lib, updates)
}
