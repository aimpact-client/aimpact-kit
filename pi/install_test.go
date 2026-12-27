package pi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aimpact-client/aimpact-kit/models"
)

type release struct {
	files   map[string]string
	corrupt bool
}

// github serves releases laid out as the official ones are. latest is the
// newest of them.
func github(t *testing.T, latest string, versions map[string]release) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/tag/"+latest, http.StatusFound)
	})
	for version, release := range versions {
		archives := map[string][]byte{
			"pi-darwin-arm64.tar.gz": tarball(t, release.files),
			"pi-windows-x64.zip":     zipped(t, release.files),
		}
		sums := ""
		for name, data := range archives {
			sums += fmt.Sprintf("%x  %s\n", sha256.Sum256(data), name)
			if release.corrupt {
				data = append(data, 0)
			}
			mux.HandleFunc("/download/"+version+"/"+name, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", fmt.Sprint(len(data)))
				w.Write(data)
			})
		}
		mux.HandleFunc("/download/"+version+"/SHA256SUMS", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, sums)
		})
	}
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s.URL
}

func tarball(t *testing.T, files map[string]string) []byte {
	var out bytes.Buffer
	compressed := gzip.NewWriter(&out)
	archive := tar.NewWriter(compressed)
	for name, text := range files {
		if err := archive.WriteHeader(&tar.Header{Name: "pi/" + name, Mode: 0o755, Size: int64(len(text)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		archive.Write([]byte(text))
	}
	archive.Close()
	compressed.Close()
	return out.Bytes()
}

func zipped(t *testing.T, files map[string]string) []byte {
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for name, text := range files {
		if name == "pi" {
			name = "pi.exe"
		}
		file, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		file.Write([]byte(text))
	}
	archive.Close()
	return out.Bytes()
}

func accept(context.Context, string) error { return nil }

func TestInstallAndUpdate(t *testing.T) {
	url := github(t, "v1.10.0", map[string]release{
		"v1.9.0":  {files: map[string]string{"pi": "old", "theme/dark.json": "{}"}},
		"v1.10.0": {files: map[string]string{"pi": "new", "theme/dark.json": "{}"}},
	})
	for _, platform := range []string{"darwin-arm64", "windows-x64"} {
		t.Run(platform, func(t *testing.T) {
			i := &Installer{Dir: filepath.Join(t.TempDir(), "pi"), Check: accept, releases: url, platform: platform}
			if version, _, err := i.Current(); version != "" || err != nil {
				t.Fatalf("before installing: Current = %q, %v", version, err)
			}
			var done, total int64
			if err := i.Install(t.Context(), "v1.9.0", func(d, n int64) { done, total = d, n }); err != nil {
				t.Fatal(err)
			}
			if done == 0 || done != total {
				t.Errorf("progress ended at %d of %d", done, total)
			}
			latest, err := i.Latest(t.Context())
			if err != nil || latest != "v1.10.0" {
				t.Fatalf("Latest = %q, %v", latest, err)
			}
			if err := i.Install(t.Context(), latest, nil); err != nil {
				t.Fatal(err)
			}
			version, executable, err := i.Current()
			if err != nil || version != "v1.10.0" {
				t.Fatalf("Current = %q, %v", version, err)
			}
			if data, _ := os.ReadFile(executable); string(data) != "new" {
				t.Errorf("executable holds %q", data)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(executable), "theme", "dark.json")); err != nil {
				t.Error(err)
			}
			wantEntries(t, i.Dir, "current", "v1.10.0")
		})
	}
}

func TestFailedUpdateKeepsTheCurrentVersion(t *testing.T) {
	url := github(t, "v2.0.0", map[string]release{
		"v1.0.0": {files: map[string]string{"pi": "good"}},
		"v2.0.0": {files: map[string]string{"pi": "bad"}},
		"v2.0.1": {files: map[string]string{"pi": "good"}, corrupt: true},
		"v2.0.2": {files: map[string]string{"pi": "good", "../../escaped": "x"}},
	})
	check := func(_ context.Context, executable string) error {
		if data, _ := os.ReadFile(executable); string(data) != "good" {
			return errors.New("offers tools")
		}
		return nil
	}
	for _, platform := range []string{"darwin-arm64", "windows-x64"} {
		i := &Installer{Dir: filepath.Join(t.TempDir(), "pi"), Check: check, releases: url, platform: platform}
		if err := i.Install(t.Context(), "v1.0.0", nil); err != nil {
			t.Fatal(err)
		}
		for version, want := range map[string]string{
			"v2.0.0": "offers tools", "v2.0.1": "checksum", "v2.0.2": "escape", "v3.0.0": "404", "../v1": "invalid version",
		} {
			if err := i.Install(t.Context(), version, nil); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s %s: %v, want an error about %q", platform, version, err, want)
			}
		}
		if version, _, err := i.Current(); version != "v1.0.0" || err != nil {
			t.Errorf("Current = %q, %v", version, err)
		}
		wantEntries(t, i.Dir, "current", "v1.0.0")
		wantEntries(t, filepath.Dir(i.Dir), "pi")
	}
}

func wantEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s holds %v, want %v", filepath.Base(dir), got, want)
	}
}

// TestOfficialRelease downloads about 50 MB from GitHub.
func TestOfficialRelease(t *testing.T) {
	if os.Getenv("KIT_PI_DOWNLOAD") == "" {
		t.Skip("set KIT_PI_DOWNLOAD to install the official release")
	}
	sidecar := os.Getenv("KIT_MODELS_BIN")
	if sidecar == "" {
		sidecar = "../sidecar/target/debug/kit-models"
	}
	r, err := models.Start(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	i, err := New(t.TempDir(), r.CheckPi)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	latest, err := i.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := i.Install(ctx, latest, nil); err != nil {
		t.Fatal(err)
	}
	_, executable, err := i.Current()
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(executable, "--version").Output()
	if err != nil || "v"+strings.TrimSpace(string(out)) != latest {
		t.Fatalf("installed Pi says %q, %v, want %s", out, err, latest)
	}
}
