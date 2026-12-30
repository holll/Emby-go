package scanner

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"emby-go/internal/store"
)

// 同一批磁盘文件、两个独立索引，避免上一次扫描留下的字段掩盖另一条路径的遗漏。
func TestScanMetadataParity(t *testing.T) {
	const good = `<movie><title>New</title><num>ABC-123</num><plot>Plot</plot><genre>Drama</genre><tag>Tag</tag><actor><name>A</name><thumb> https://media.test/a.jpg </thumb></actor></movie>`
	const broken = `<movie><title>Broken`
	for _, tc := range []struct {
		name, stem, own, shared, status, title, note string
	}{
		{"ordinary", "Film", good, "", "success", "New", ""},
		{"missing", "Film", "", "", "pending", "", ""},
		{"no CD1", "Film-CD2", "", good, "pending", "", ""},
		{"CD1 wins", "Film-CD1", good, `<movie><title>Shared</title></movie>`, "success", "New", ""},
		{"shared recovery", "Film-CD1", broken, good, "manual", "New", ""},
		{"shared missing", "Film-CD1", broken, "", "manual", "Old", "Film-CD1.nfo"},
		{"both broken", "Film-CD1", broken, broken, "manual", "Old", "Film.nfo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, tc.stem+".strm")
			sidecar := filepath.Join(root, tc.stem+".nfo")
			scanWrite(t, source, "https://media.test/file.MKV?i=1\n")
			if tc.stem == "Film-CD1" {
				scanWrite(t, filepath.Join(root, "Film-CD2.strm"), "https://media.test/part2.mp4")
			}
			if tc.own != "" {
				scanWrite(t, sidecar, tc.own)
			}
			if tc.shared != "" {
				scanWrite(t, filepath.Join(root, "Film.nfo"), tc.shared)
			}
			if err := os.Mkdir(filepath.Join(root, "extrafanart"), 0755); err != nil {
				t.Fatal(err)
			}
			for _, image := range []string{tc.stem + ".strm.poster.jpg", "poster.webp", "fanart.jpg", "landscape.png", "extrafanart/fanart10.jpg", "extrafanart/fanart2.webp"} {
				scanWrite(t, filepath.Join(root, image), "fixture")
			}
			scan := func(full bool) (store.Movie, []store.ActorRef) {
				t.Helper()
				s := newStore(t, t.TempDir())
				lib, err := s.AddLibrary("L", root)
				if err != nil {
					t.Fatal(err)
				}
				if tc.status == "manual" {
					_, err = s.IndexMovie(store.Movie{LibraryID: lib.ID, SourcePath: source, NFOPath: sidecar, Status: "manual", Title: "Old"}, 0, time.Unix(1, 0), []store.ActorRef{{Name: "Old actor"}})
					if err != nil {
						t.Fatal(err)
					}
				}
				var result Result
				if full {
					result, err = ScanWithOptions(t.Context(), s, lib, ScanOptions{Mode: ScanModeFull}, nil)
				} else {
					result, err = RescanOne(s, lib, source)
				}
				if err != nil || result.CleanupPerformed != full {
					t.Fatalf("full=%t: %+v %v", full, result, err)
				}
				m, err := s.Movie(mustID(t, s, source))
				if err != nil || m.Status != tc.status || m.Title != tc.title || m.SourceContainer != "mkv" {
					t.Fatalf("full=%t: %+v %v", full, m, err)
				}
				actors, err := s.Actors(m.ID)
				if err != nil {
					t.Fatal(err)
				}
				if tc.note != "" {
					if !strings.HasPrefix(m.LastScrapeError, store.ScanNFONotePrefix+filepath.Join(root, tc.note)+":") || len(actors) != 1 || actors[0].Name != "Old actor" {
						t.Fatalf("lost old metadata or wrong unreadable file: %+v %v", m, actors)
					}
				} else if m.LastScrapeError != "" || m.PosterPath != source+".poster.jpg" ||
					m.BackdropPath != filepath.Join(root, "fanart.jpg") || m.LandscapePath != filepath.Join(root, "landscape.png") ||
					len(m.ExtraBackdrops) != 2 || filepath.Base(m.ExtraBackdrops[0]) != "fanart2.webp" {
					t.Fatalf("wrong artwork or stale error: %+v", m)
				}
				if tc.title == "New" && (len(actors) != 1 || actors[0].Name != "A" || actors[0].AvatarURL != "https://media.test/a.jpg") {
					t.Fatalf("wrong actor: %+v", actors)
				}
				m.CreatedAt, m.UpdatedAt = "", ""
				return m, actors
			}
			one, oneActors := scan(false)
			full, fullActors := scan(true)
			if !reflect.DeepEqual(one, full) || !slices.Equal(oneActors, fullActors) {
				t.Fatalf("single=%+v %v\nfull=%+v %v", one, oneActors, full, fullActors)
			}
		})
	}
}

// 单文件保留主图探测失败时的回退；整库不能以残缺图片快照发布指纹或执行清理。
func TestScanArtworkReadErrorPolicy(t *testing.T) {
	root, s, lib := scanFixture(t)
	path := filepath.Join(root, "A.strm")
	fallback := filepath.Join(root, "poster.jpg")
	scanWrite(t, fallback, "poster")
	if err := os.Symlink("poster.webp", filepath.Join(root, "poster.webp")); err != nil {
		t.Skip(err)
	}
	if r, err := RescanOne(s, lib, path); err != nil || r.Success != 1 {
		t.Fatalf("single=%+v %v", r, err)
	}
	m, err := s.Movie(mustID(t, s, path))
	if err != nil || m.PosterPath != fallback {
		t.Fatalf("poster=%q %v", m.PosterPath, err)
	}
	r, err := ScanWithOptions(t.Context(), s, lib, ScanOptions{Mode: ScanModeFull}, nil)
	if !errors.Is(err, ErrScanIncomplete) || !r.Incomplete || r.CleanupPerformed || r.Failed != 1 {
		t.Fatalf("full=%+v %v", r, err)
	}
}
