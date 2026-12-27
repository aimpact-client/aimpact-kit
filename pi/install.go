// Package pi installs and updates the official standalone build of Pi in a
// directory the app owns. It needs neither Node.js nor administrator rights.
package pi

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

const releases = "https://github.com/earendil-works/pi/releases"

// Installer keeps one version of Pi in Dir.
type Installer struct {
	// Dir belongs to the installer, which deletes old versions from it.
	Dir string
	// Check must accept a new version before it replaces the current one. New
	// releases reach users without passing through us, so this is where the
	// app makes sure that Pi still behaves; see models.Runtime.CheckPi.
	Check func(ctx context.Context, executable string) error

	releases string // replaced in tests
	platform string // replaced in tests
}

// New returns an installer for this computer.
func New(dir string, check func(ctx context.Context, executable string) error) (*Installer, error) {
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	switch runtime.GOOS {
	case "darwin", "linux", "windows":
	default:
		arch = ""
	}
	if arch == "" {
		return nil, fmt.Errorf("pi: no official build for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	return &Installer{Dir: dir, Check: check, releases: releases, platform: runtime.GOOS + "-" + arch}, nil
}

var versionPattern = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// Current returns the installed version, such as v1.12.0, and its executable.
// Both are empty when Pi is not installed here.
func (i *Installer) Current() (version, executable string, err error) {
	data, err := os.ReadFile(filepath.Join(i.Dir, "current"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	version = string(data)
	if !versionPattern.MatchString(version) {
		return "", "", fmt.Errorf("pi: damaged installation in %s", i.Dir)
	}
	executable = i.executable(filepath.Join(i.Dir, version))
	if _, err := os.Stat(executable); err != nil {
		return "", "", err
	}
	return version, executable, nil
}

func (i *Installer) executable(dir string) string {
	if strings.HasPrefix(i.platform, "windows-") {
		return filepath.Join(dir, "pi.exe")
	}
	return filepath.Join(dir, "pi")
}

// Latest returns the newest official version.
func (i *Installer) Latest(ctx context.Context) (string, error) {
	// The page redirects to the release. Unlike GitHub's API, it does not limit
	// how often the computers behind one address may ask.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := get(ctx, client, i.releases+"/latest")
	if err != nil {
		return "", err
	}
	res.Body.Close()
	version := path.Base(res.Header.Get("Location"))
	if !versionPattern.MatchString(version) {
		return "", fmt.Errorf("pi: GitHub answered %s without a version", res.Status)
	}
	return version, nil
}

// Install downloads version, checks it and makes it the current one. When it
// fails, the previous version stays in use. progress may be nil; total is -1
// while unknown.
func (i *Installer) Install(ctx context.Context, version string, progress func(done, total int64)) error {
	if !versionPattern.MatchString(version) {
		return fmt.Errorf("pi: invalid version %q", version)
	}
	if err := os.MkdirAll(i.Dir, 0o700); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(i.Dir, "new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)

	name := "pi-" + i.platform + ".tar.gz"
	unpack := untar
	if strings.HasPrefix(i.platform, "windows-") {
		name, unpack = "pi-"+i.platform+".zip", unzip
	}
	archive := filepath.Join(staging, name)
	if err := i.download(ctx, version, name, archive, progress); err != nil {
		return err
	}
	unpacked := filepath.Join(staging, "pi")
	if err := os.Mkdir(unpacked, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(unpacked) // keeps every entry inside
	if err != nil {
		return err
	}
	err = unpack(archive, root)
	root.Close()
	if err != nil {
		return fmt.Errorf("pi: unpack %s: %w", name, err)
	}
	if err := i.Check(ctx, i.executable(unpacked)); err != nil {
		return fmt.Errorf("pi: %s is not usable: %w", version, err)
	}
	return i.activate(version, unpacked)
}

func (i *Installer) activate(version, unpacked string) error {
	previous, _, err := i.Current()
	if err != nil {
		previous = "" // a damaged installation is what installing again repairs
	}
	target := filepath.Join(i.Dir, version)
	if previous == version {
		return nil
	}
	if err := os.RemoveAll(target); err != nil {
		return err
	}
	if err := os.Rename(unpacked, target); err != nil {
		return err
	}
	pointer := filepath.Join(i.Dir, "current")
	if err := os.WriteFile(pointer+".new", []byte(version), 0o600); err != nil {
		return err
	}
	if err := os.Rename(pointer+".new", pointer); err != nil {
		return err
	}
	// Windows keeps the files of a running Pi. The next update removes them.
	entries, err := os.ReadDir(i.Dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if versionPattern.MatchString(entry.Name()) && entry.Name() != version {
			os.RemoveAll(filepath.Join(i.Dir, entry.Name()))
		}
	}
	return nil
}

func (i *Installer) download(ctx context.Context, version, name, to string, progress func(done, total int64)) error {
	base := i.releases + "/download/" + version + "/"
	res, err := get(ctx, http.DefaultClient, base+"SHA256SUMS")
	if err != nil {
		return err
	}
	sums, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	res.Body.Close()
	if err != nil {
		return err
	}
	want := ""
	for line := range strings.Lines(string(sums)) {
		if fields := strings.Fields(line); len(fields) == 2 && fields[1] == name {
			want = fields[0]
		}
	}
	if want == "" {
		return fmt.Errorf("pi: %s has no checksum for %s", version, name)
	}

	res, err = get(ctx, http.DefaultClient, base+name)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	file, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	body := &counter{Reader: res.Body, total: res.ContentLength, progress: progress}
	if _, err := io.Copy(io.MultiWriter(file, hash), body); err != nil {
		return fmt.Errorf("pi: download: %w", err)
	}
	if hex.EncodeToString(hash.Sum(nil)) != want {
		return fmt.Errorf("pi: %s does not match its official checksum", name)
	}
	return file.Close()
}

type counter struct {
	io.Reader
	done, total int64
	progress    func(done, total int64)
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.done += int64(n)
	if c.progress != nil && n > 0 {
		c.progress(c.done, c.total)
	}
	return n, err
}

func get(ctx context.Context, client *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("pi: %w", err)
	}
	if res.StatusCode >= 400 {
		res.Body.Close()
		return nil, fmt.Errorf("pi: %s answered %s", url, res.Status)
	}
	return res, nil
}

// untar unpacks a release for macOS or Linux, whose files are all in pi/.
func untar(archive string, root *os.Root) error {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	for entries := tar.NewReader(unzipped); ; {
		entry, err := entries.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.Typeflag == tar.TypeDir {
			continue
		}
		name, ok := strings.CutPrefix(entry.Name, "pi/")
		if !ok || entry.Typeflag != tar.TypeReg {
			return fmt.Errorf("unexpected entry %q", entry.Name)
		}
		if err := write(root, name, entry.FileInfo().Mode(), entries); err != nil {
			return err
		}
	}
}

// unzip unpacks a release for Windows, which has no outer directory.
func unzip(archive string, root *os.Root) error {
	files, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer files.Close()
	for _, entry := range files.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		if !entry.Mode().IsRegular() {
			return fmt.Errorf("unexpected entry %q", entry.Name)
		}
		body, err := entry.Open()
		if err != nil {
			return err
		}
		err = write(root, entry.Name, entry.Mode(), body)
		body.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func write(root *os.Root, name string, mode fs.FileMode, body io.Reader) error {
	name = filepath.FromSlash(name)
	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600|mode.Perm()&0o100)
	if err != nil {
		return err
	}
	if _, err := io.Copy(file, body); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
