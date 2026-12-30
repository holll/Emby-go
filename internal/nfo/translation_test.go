package nfo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkReadTranslationSnapshot(b *testing.B) {
	const actor = `<actor><name>Actor</name><role>Role</role><thumb>portrait.jpg</thumb></actor>`
	body := `<movie><num>ABC-123</num><title>old</title><originaltitle>source</originaltitle><sorttitle>sort</sorttitle><plot>text &amp; more</plot><lockedfields>SortName</lockedfields><lockdata>false</lockdata>` + strings.Repeat(actor, 32) + `</movie>`
	path := filepath.Join(b.TempDir(), "movie.nfo")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		if _, err := ReadTranslationSnapshot(path); err != nil {
			b.Fatal(err)
		}
	}
}

func TestTranslationDirectFieldsAndDuplicateConflict(t *testing.T) {
	const initial = "\ufeff" + `<movie xmlns:x="urn:vendor"><x:title>extension</x:title><x:lockdata>true</x:lockdata><extra><plot>nested</plot><lockedfields>Name</lockedfields></extra><!--keep--><title> A &amp; <![CDATA[B]]><b>ignored</b>C </title><title lang="en">duplicate</title><num/><num>ignored</num><originaltitle> source </originaltitle><plot>text</plot><lockedfields> sortname | OVERVIEW </lockedfields><lockedfields>Name</lockedfields><lockdata>false</lockdata><lockdata>true</lockdata></movie>`
	path := writeTempNFO(t, initial)
	snap, err := ReadTranslationSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Title != "A & BC" || snap.OriginalTitle != "source" || snap.Number != "" || snap.Plot != "text" || snap.TitleLocked || !snap.SortTitleLocked || !snap.PlotLocked {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if changed, err := CommitTranslation(t.Context(), path, snap, "", "new"); changed || !errors.Is(err, ErrTranslationConflict) {
		t.Fatalf("plot lock: %v %v", changed, err)
	}
	for _, edit := range []string{
		strings.Replace(initial, `lang="en"`, `lang="de"`, 1),
		strings.Replace(initial, `<lockdata>true</lockdata>`, `<lockdata>True</lockdata>`, 1),
		strings.Replace(initial, `&amp;`, `&#38;`, 1),
	} {
		if err := os.WriteFile(path, []byte(edit), 0600); err != nil {
			t.Fatal(err)
		}
		if changed, err := CommitTranslation(t.Context(), path, snap, "new", ""); changed || !errors.Is(err, ErrTranslationConflict) {
			t.Fatalf("raw block change: %v %v", changed, err)
		}
	}
	// An unrelated edit shifts every subsequent byte position, without invalidating the snapshot.
	external := strings.Replace(initial, "extension", "longer extension", 1)
	if err := os.WriteFile(path, []byte(external), 0600); err != nil {
		t.Fatal(err)
	}
	if changed, err := CommitTranslation(t.Context(), path, snap, "new", ""); !changed || err != nil {
		t.Fatalf("commit: %v %v", changed, err)
	}
	want := strings.Replace(external, `<title> A &amp; <![CDATA[B]]><b>ignored</b>C </title><title lang="en">duplicate</title>`, `<title>new</title><title>new</title>`, 1)
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Fatalf("unexpected rewrite: %s (%v)", got, err)
	}
}

func TestTranslationMovieRootAndLockData(t *testing.T) {
	path := writeTempNFO(t, `<movie><lockdata> TRUE </lockdata></movie>`)
	snap, err := ReadTranslationSnapshot(path)
	if err != nil || !snap.TitleLocked || !snap.SortTitleLocked || !snap.PlotLocked {
		t.Fatalf("lockdata: %+v %v", snap, err)
	}
	for _, body := range []string{`<movie/>`, `<movie xmlns="urn:vendor"></movie>`, `<movie><title>bad</movie>`, `<movie></movie><movie></movie>`, `<other><!--</movie>--></other>`} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadTranslationSnapshot(path); err == nil {
			t.Fatalf("accepted %s", body)
		}
		if changed, err := CommitTranslation(t.Context(), path, snap, "new", ""); changed || err == nil || errors.Is(err, ErrTranslationConflict) {
			t.Fatalf("did not revalidate %s: %v %v", body, changed, err)
		}
	}
}

func TestTranslationMissingFieldsAndSelectiveUpdate(t *testing.T) {
	for _, body := range []string{"<movie></movie>", "<movie>\n\t<num>42</num>\n</movie>", `<movie><title/><plot>old</plot></movie>`} {
		path := writeTempNFO(t, body)
		snap, err := ReadTranslationSnapshot(path)
		if err != nil {
			t.Fatal(err)
		}
		indent := childIndent(body)
		want := upsertScalar(body, "title", "A & B", indent)
		want = upsertScalar(want, "sorttitle", "A & B", indent)
		want = upsertScalar(want, "plot", "<text>", indent)
		if changed, err := CommitTranslation(t.Context(), path, snap, "A & B", "<text>"); !changed || err != nil || readTempNFO(t, path) != want {
			t.Fatalf("insert into %q: %v %v, want %q", body, changed, err, want)
		}
		snap, err = ReadTranslationSnapshot(path)
		if err != nil {
			t.Fatal(err)
		}
		if changed, err := CommitTranslation(t.Context(), path, snap, "A & B", "<text>"); changed || err != nil {
			t.Fatalf("no-op: %v %v", changed, err)
		}
	}
}

func TestTranslationCASAndPreservation(t *testing.T) {
	const initial = `<?xml version="1.0"?><movie><num>ABC-123</num><title>old</title><originaltitle>original</originaltitle><sorttitle>old sort</sorttitle><plot>source plot</plot><!--keep--><extra attr="1"><title>nested</title></extra></movie>`
	for _, tag := range []string{"title", "originaltitle", "sorttitle", "num", "plot", "lockedfields", "lockdata"} {
		t.Run(tag, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "movie.nfo")
			if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
				t.Fatal(err)
			}
			snap, err := ReadTranslationSnapshot(path)
			if err != nil {
				t.Fatal(err)
			}
			concurrent := upsertScalar(initial, tag, "external edit", "  ")
			if err := os.WriteFile(path, []byte(concurrent), 0600); err != nil {
				t.Fatal(err)
			}
			if changed, err := CommitTranslation(context.Background(), path, snap, "译名", "译简介"); changed || !errors.Is(err, ErrTranslationConflict) {
				t.Fatalf("changed=%v err=%v", changed, err)
			}
			raw, _ := os.ReadFile(path)
			if string(raw) != concurrent {
				t.Fatal("conflicting edit overwritten")
			}
		})
	}
	path := filepath.Join(t.TempDir(), "movie.nfo")
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	snap, err := ReadTranslationSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	external := strings.Replace(initial, "<!--keep-->", "<!--external-->", 1)
	if err := os.WriteFile(path, []byte(external), 0600); err != nil {
		t.Fatal(err)
	}
	changed, err := CommitTranslation(context.Background(), path, snap, "译名", "译简介")
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	raw, _ := os.ReadFile(path)
	for _, keep := range []string{`<?xml version="1.0"?>`, `<!--external-->`, `<extra attr="1"><title>nested</title></extra>`, `<originaltitle>original</originaltitle>`, `<title>译名</title>`, `<sorttitle>译名</sorttitle>`} {
		if !strings.Contains(string(raw), keep) {
			t.Fatalf("lost %s in %s", keep, raw)
		}
	}
}

func TestTranslationCancellationMissingAndSortLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.nfo")
	if _, err := ReadTranslationSnapshot(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	const raw = `<movie><originaltitle>source</originaltitle><title>old</title><sorttitle>manual</sorttitle><lockedfields>SortName</lockedfields></movie>`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	snap, err := ReadTranslationSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if changed, err := CommitTranslation(ctx, path, snap, "translated", ""); changed || !errors.Is(err, context.Canceled) {
		t.Fatalf("%v %v", changed, err)
	}
	b, _ := os.ReadFile(path)
	if string(b) != raw {
		t.Fatal("canceled write happened")
	}
	if _, err := CommitTranslation(context.Background(), path, snap, "translated", ""); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(path)
	if !strings.Contains(string(b), "<sorttitle>manual</sorttitle>") {
		t.Fatal("sort lock ignored")
	}
}
