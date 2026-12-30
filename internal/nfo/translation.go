package nfo

import (
	"context"
	"errors"
	"slices"
	"strings"
)

// ErrTranslationConflict means a source, destination or field lock changed
// while translation was in flight. The caller must obtain a new snapshot.
var ErrTranslationConflict = errors.New("nfo: translation source, destination or locks changed")

// TranslationSnapshot is an immutable optimistic-write token. Only direct movie
// children are considered; extension elements and nested names are never sources.
type TranslationSnapshot struct {
	OriginalTitle   string
	Title           string
	SortTitle       string
	Plot            string
	Number          string
	TitleLocked     bool
	PlotLocked      bool
	SortTitleLocked bool
	path            string
	fields          map[string]*scalarField
}

func translationSnapshot(path, text string) (TranslationSnapshot, []directElement, int, error) {
	fields := map[string]*scalarField{
		"originaltitle": {}, "title": {}, "sorttitle": {}, "plot": {}, "num": {},
		"lockedfields": {}, "lockdata": {},
	}
	elements, closing, err := movieElements(text, fields)
	if err != nil {
		return TranslationSnapshot{}, nil, 0, err
	}
	locks := lockedFieldTags(fields["lockedfields"].value, fields["lockdata"].value)
	return TranslationSnapshot{
		OriginalTitle: fields["originaltitle"].value, Title: fields["title"].value,
		SortTitle: fields["sorttitle"].value, Plot: fields["plot"].value, Number: fields["num"].value,
		TitleLocked: locks["title"], PlotLocked: locks["plot"], SortTitleLocked: locks["sorttitle"],
		path: path, fields: fields,
	}, elements, closing, nil
}

// ReadTranslationSnapshot holds the normal NFO path lock only for the read, not
// during any network operation. It never creates a missing sidecar.
func ReadTranslationSnapshot(path string) (TranslationSnapshot, error) {
	defer lockNFOPath(path)()
	raw, err := ReadFile(path)
	if err != nil {
		return TranslationSnapshot{}, err
	}
	snap, _, _, err := translationSnapshot(path, string(raw))
	return snap, err
}

// CommitTranslation rechecks selected sources, destinations and locks under the
// same lock as every other NFO writer. Nonempty values are explicit updates;
// originaltitle, unselected fields and unknown XML are preserved byte-for-byte.
// Context is checked again immediately before the atomic write.
func CommitTranslation(ctx context.Context, path string, snap TranslationSnapshot, title, plot string) (bool, error) {
	defer lockNFOPath(path)()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if snap.path != path || snap.fields == nil {
		return false, ErrTranslationConflict
	}
	raw, err := ReadFile(path)
	if err != nil {
		return false, err
	}
	text := string(raw)
	current, elements, closing, err := translationSnapshot(path, text)
	if err != nil {
		return false, err
	}
	tags := []string{"lockedfields", "lockdata"}
	if title != "" {
		tags = append(tags, "originaltitle", "title", "num")
		if !snap.SortTitleLocked {
			tags = append(tags, "sorttitle")
		}
	}
	if plot != "" {
		tags = append(tags, "plot")
	}
	for _, tag := range tags {
		if !slices.Equal(current.fields[tag].blocks, snap.fields[tag].blocks) {
			return false, ErrTranslationConflict
		}
	}
	if (title != "" && current.TitleLocked) || (plot != "" && current.PlotLocked) {
		return false, ErrTranslationConflict
	}
	// 原偏移只用于本次重读的文本。先插末尾缺失项，再从后向前替换全部同名块。
	replacements := make(map[string]string)
	var missing []string
	indent := childIndent(text)
	for _, tag := range []string{"title", "sorttitle", "plot"} {
		value := title
		if tag == "plot" {
			value = plot
		}
		field := current.fields[tag]
		if value == "" || field.value == value || (tag == "sorttitle" && current.SortTitleLocked) {
			continue
		}
		block := "<" + tag + ">" + escape(value) + "</" + tag + ">"
		if len(field.blocks) == 0 {
			missing = append(missing, indent+block)
		} else {
			replacements[tag] = block
		}
	}
	if len(missing) != 0 {
		text = insertAtClosing(text, closing, strings.Join(missing, "\n"))
	}
	for _, e := range slices.Backward(elements) {
		if block, ok := replacements[e.name.Local]; ok && e.name.Space == "" {
			text = text[:e.start] + block + text[e.end:]
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if text == string(raw) {
		return false, nil
	}
	if err := writeFileAtomic(path, text); err != nil {
		return false, err
	}
	return true, nil
}
