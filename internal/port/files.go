package port

import (
	"context"
	"io"
	"strings"
	"time"
)

// The two directories of the computer that its volumes hold, the only ones
// Files reaches: what is in them survives a reset.
const (
	HomeDir      = "/home/ubuntu"
	WorkspaceDir = "/workspace"
)

// MaxUploadBytes caps one file a client uploads.
const MaxUploadBytes = 100 << 20

// GuestPath is an absolute, clean path under HomeDir or WorkspaceDir, or
// one of the two.
type GuestPath string

// Validate rejects any other path, so no ".." or link in the path's text
// leaves the two directories.
func (p GuestPath) Validate() error {
	s := string(p)

	switch {
	case !canonicalPath(s):
	case s == HomeDir || s == WorkspaceDir || strings.HasPrefix(s, HomeDir+"/") || strings.HasPrefix(s, WorkspaceDir+"/"):
		return nil
	}

	return &InvalidError{Field: "path", Reason: "must be a clean absolute path under " + HomeDir + " or " + WorkspaceDir}
}

// FileKind is what a directory entry is.
type FileKind string

const (
	FileRegular FileKind = "file"
	FileDir     FileKind = "dir"
	// FileLink: a symbolic link. Files never follows one, so a link cannot
	// lead out of the two directories.
	FileLink FileKind = "link"
	// FileOther: a device, socket or pipe.
	FileOther FileKind = "other"
)

// FileEntry is one entry of a directory on the computer.
type FileEntry struct {
	Path    GuestPath
	Kind    FileKind
	Size    int64
	ModTime time.Time
}

// Files is how a person reaches the files of p's computer under HomeDir and
// WorkspaceDir. Every use case needs the computer Ready and fails with
// ErrConflict otherwise. A path that names nothing fails with ErrNotFound; a
// path whose kind does not suit the use case, such as a directory to read,
// with ErrConflict. No use case follows a symbolic link.
type Files interface {
	// ListFiles returns the entries of directory dir, by name.
	ListFiles(ctx context.Context, p Principal, dir GuestPath) ([]FileEntry, error)

	// OpenFile returns regular file file's entry and a reader of its bytes,
	// which the caller closes.
	OpenFile(ctx context.Context, p Principal, file GuestPath) (FileEntry, io.ReadCloser, error)

	// UploadFile writes the bytes of r to file, replacing a regular file
	// there, as the desktop user owns it, and returns its entry. More than
	// MaxUploadBytes fails with an *InvalidError for file and writes
	// nothing; a directory at file, or none at its parent, fails with
	// ErrConflict.
	UploadFile(ctx context.Context, p Principal, file GuestPath, r io.Reader) (FileEntry, error)
}
