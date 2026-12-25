package git

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

// FileReader is a provider that can read a repository's files. It uses the provider's API,
// because the image Vesta runs in has no git.
type FileReader interface {
	// Head is the newest commit on a branch.
	Head(ctx context.Context, conn Connection, repo RepoRef, branch string) (string, error)
	// YAMLFiles reads the YAML files at or under dir as of one commit, by their path in the
	// repository. A dir that does not exist has no files.
	YAMLFiles(ctx context.Context, conn Connection, repo RepoRef, sha, dir string) (map[string][]byte, error)
}

const (
	maxFiles     = 1000
	maxFileSize  = 1 << 20
	maxFilesSize = 10 << 20
	maxArchive   = 500 << 20
)

// FileSet collects the YAML files under one folder, within limits: the repository is not
// under Vesta's control and its files are held in memory.
type FileSet struct {
	dir   string
	size  int
	Files map[string][]byte
}

func NewFileSet(dir string) *FileSet { return &FileSet{dir: CleanDir(dir), Files: map[string][]byte{}} }

// CleanDir is a folder as repository paths write it: no leading slash, "" for the root.
func CleanDir(dir string) string {
	return strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(dir)), "/")
}

func IsYAML(name string) bool {
	return strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")
}

// Wants reports whether a file belongs in the set.
func (s *FileSet) Wants(name string) bool {
	return IsYAML(name) && (s.dir == "" || name == s.dir || strings.HasPrefix(name, s.dir+"/"))
}

func (s *FileSet) Add(name string, r io.Reader) error {
	body, err := io.ReadAll(io.LimitReader(r, maxFileSize+1))
	if err != nil {
		return fmt.Errorf("reading %s: %w", name, err)
	}
	if len(body) > maxFileSize {
		return fmt.Errorf("%s is larger than 1 MB", name)
	}
	s.size += len(body)
	if len(s.Files) >= maxFiles || s.size > maxFilesSize {
		return fmt.Errorf("too many YAML files; point Vesta at a folder that holds only its own")
	}
	s.Files[name] = body
	return nil
}

var errArchiveTooLarge = errors.New("the repository is larger than 500 MB")

type cappedReader struct {
	r    io.Reader
	left int64
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errArchiveTooLarge
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}

// AddArchive takes the wanted files out of a .tar.gz as it streams past. nested says whether
// the provider wraps everything in one top folder.
func (s *FileSet) AddArchive(r io.Reader, nested bool) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("reading the archive: %w", err)
	}
	defer gz.Close()
	// Counted after unpacking, which is what a small malicious archive would inflate.
	tr := tar.NewReader(&cappedReader{r: gz, left: maxArchive})
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading the archive: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := h.Name
		if nested {
			_, name, _ = strings.Cut(name, "/")
		}
		if name = CleanDir(name); s.Wants(name) {
			if err := s.Add(name, tr); err != nil {
				return err
			}
		}
	}
}
