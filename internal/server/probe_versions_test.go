package server

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"emby-go/internal/nfo"
	"emby-go/internal/scanner"
)

func TestProbeAlternateVersionMediaSources(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	// Cover the usual anchor-first group and a group whose existing marked
	// default stays first when the unmarked anchor is added later.
	for _, markedDefault := range []bool{false, true} {
		t.Run(fmt.Sprintf("marked_default=%t", markedDefault), func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "MOV-123")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			primary := filepath.Join(dir, "MOV-123.strm")
			alternate := filepath.Join(dir, "MOV-123-UC.strm")
			if markedDefault {
				primary, alternate = alternate, primary
			}
			nfoPath := filepath.Join(dir, "MOV-123.nfo")
			const primaryURL = "https://fixture.invalid/Movie%20Blu-ray.mp4"
			const alternateURL = "https://fixture.invalid/alternate.mkv?name=BluRay"
			writeFile(t, primary, primaryURL+"\n")
			writeFile(t, nfoPath, `<movie><title>Version fixture</title><fileinfo><streamdetails><video><codec>h264</codec><width>3840</width><height>2160</height></video></streamdetails></fileinfo></movie>`)
			a, ts, token := newProbeTestApp(t, root)
			a.startupWG.Wait()
			binary := filepath.Join(t.TempDir(), "ffprobe")
			// The alternate supplies only container bit_rate, as some MKV probes do.
			if err := os.WriteFile(binary, []byte(`#!/bin/sh
if [ "$1" = -version ]; then echo 'ffprobe version fixture'; exit 0; fi
for input do :; done
case "$input" in
  */Movie*Blu-ray.mp4) echo '{"streams":[{"codec_type":"video","codec_name":"h264","width":3840,"height":2160,"bit_rate":"2000000"}],"format":{"duration":"20","size":"5000000","bit_rate":"2000000"}}' ;;
  */alternate.mkv\?*) echo '{"streams":[{"codec_type":"video","codec_name":"hevc","width":1920,"height":1080,"avg_frame_rate":"25/1"}],"format":{"duration":"12","size":"5250000","bit_rate":"3500000"}}' ;;
  *) exit 1 ;;
esac
`), 0o755); err != nil {
				t.Fatal(err)
			}
			a.cfg.FFProbePath = binary
			id, err := a.db.MovieIDByPath(primary)
			if err != nil {
				t.Fatal(err)
			}
			call := func(method, path, tok, body string) (*http.Response, map[string]any) {
				return embyCall(t, ts, method, path, tok, body)
			}
			playback := fmt.Sprintf("/Items/%d/PlaybackInfo", id)
			primaryName, alternateName := "原版", "中文无码"
			if markedDefault {
				primaryName, alternateName = alternateName, primaryName
			}
			if resp, body := call(http.MethodGet, playback, token, ""); resp.StatusCode != http.StatusOK || body["MediaSources"].([]any)[0].(map[string]any)["Name"] != primaryName {
				t.Fatalf("unbound NFO dimensions must not label a source: %d %v", resp.StatusCode, body)
			}
			single := fmt.Sprintf("/api/admin/items/%d/probe", id)
			if resp, body := call(http.MethodPost, single, token, ""); resp.StatusCode != http.StatusOK {
				t.Fatalf("seed primary probe: %d %v", resp.StatusCode, body)
			}
			writeFile(t, alternate, alternateURL+"\n")
			if _, err := scanner.ScanWithOptions(t.Context(), a.db, onlyLibrary(t, a), scanner.ScanOptions{Mode: scanner.ScanModeIncremental}, nil); err != nil {
				t.Fatal(err)
			}
			movie, err := a.db.Movie(id)
			if err != nil || movie.SourcePath != primary || len(movie.AlternateVersions) != 1 || movie.AlternateVersions[0].Path != alternate {
				t.Fatalf("unexpected scanned versions: %+v, %v", movie, err)
			}
			detail := fmt.Sprintf("/emby/Users/1/Items/%d", id)
			checkSources := func(path string, wantAlternate bool) {
				t.Helper()
				resp, body := call(http.MethodGet, path, token, "")
				sources, _ := body["MediaSources"].([]any)
				if resp.StatusCode != http.StatusOK || len(sources) != 2 {
					t.Fatalf("%s: %d %v", path, resp.StatusCode, body)
				}
				main, alt := sources[0].(map[string]any), sources[1].(map[string]any)
				if main["Path"] != primary || main["Name"] != primaryName+" · 4K · 蓝光" || main["Bitrate"] != float64(2000000) || alt["Path"] != alternate || alt["Id"] != mediaSourceIDFor(movie, alternate) {
					t.Fatalf("%s: wrong source order, name or default bitrate: %v", path, sources)
				}
				if !wantAlternate {
					if alt["Name"] != alternateName || alt["Bitrate"] != nil || alt["Size"] != nil {
						t.Fatalf("%s: unprobed version borrowed data: %v", path, alt)
					}
					return
				}
				if alt["Name"] != alternateName+" · 1080p" || alt["Bitrate"] != float64(3500000) || alt["Size"] != float64(5250000) || alt["RunTimeTicks"] != float64(12*10000000) || alt["MediaStreams"].([]any)[0].(map[string]any)["Width"] != float64(1920) {
					t.Fatalf("%s: alternate lacks its own probe data: %v", path, alt)
				}
			}
			checkSources(playback, false)
			for _, want := range []struct{ success, skipped float64 }{{1, 1}, {0, 2}} {
				resp, start := call(http.MethodPost, "/api/admin/probe/media", token, `{"only_missing":true}`)
				if resp.StatusCode != http.StatusAccepted || start["total"] != float64(2) {
					t.Fatalf("batch did not enumerate both .strm files: %d %v", resp.StatusCode, start)
				}
				if status := waitProbeDone(t, call, token); status["success"] != want.success || status["skipped"] != want.skipped || status["failed"] != float64(0) {
					t.Fatalf("batch probe: %v, want %+v", status, want)
				}
			}
			checkSources(playback, true)
			checkSources(detail, true)
			writeFile(t, alternate, alternateURL+"\n\n") // Same URL, different STRM hash.
			checkSources(detail, false)
			resp, body := call(http.MethodPost, single, token, "")
			files, _ := body["files"].([]any)
			if resp.StatusCode != http.StatusOK || len(files) != 2 || files[1].(map[string]any)["kind"] != "version" {
				t.Fatalf("single probe did not refresh alternate: %d %v", resp.StatusCode, body)
			}
			checkSources(detail, true)
			meta, err := nfo.Read(nfoPath)
			_, primaryHash, hashErr := scanner.ReadSourceWithHash(primary)
			if err != nil || hashErr != nil || meta.FileInfo == nil || meta.FileInfo.ProbeHash != primaryHash {
				t.Fatalf("alternate overwrote shared NFO binding: %+v, %v, %v", meta.FileInfo, err, hashErr)
			}
			// An alternate's sidecar is its only output. An unwritable target
			// must not be counted as success just because ffprobe returned JSON.
			if !markedDefault {
				sidecar := mediaInfoPath(alternate)
				if err := os.Remove(sidecar); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(sidecar, 0o755); err != nil {
					t.Fatal(err)
				}
				resp, body := call(http.MethodPost, single, token, "")
				files, _ := body["files"].([]any)
				failures, _ := body["failures"].([]any)
				if resp.StatusCode != http.StatusOK || len(files) != 1 || len(failures) != 1 {
					t.Fatalf("sidecar failure must be a partial success: %d %v", resp.StatusCode, body)
				}
				if resp, body := call(http.MethodPost, "/api/admin/probe/media", token, `{"only_missing":true}`); resp.StatusCode != http.StatusAccepted {
					t.Fatalf("start batch: %d %v", resp.StatusCode, body)
				}
				if status := waitProbeDone(t, call, token); status["failed"] != float64(1) || status["skipped"] != float64(1) {
					t.Fatalf("sidecar failure incorrectly counted: %v", status)
				}
			}
		})
	}
}
