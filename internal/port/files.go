package port

import (
	"context"
	"io"
	"slices"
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

// maxNameBytes is the longest name a file can have on the guest's Linux,
// NAME_MAX: a longer one names no file, so it is the client's mistake.
const maxNameBytes = 255

// ErrUploadTooLarge refuses an upload of more than MaxUploadBytes.
var ErrUploadTooLarge error = &InvalidError{Field: "body", Reason: "must be at most 100 MiB"}

// GuestPath is an absolute, clean path under HomeDir or WorkspaceDir, or
// one of the two, each of whose names is at most maxNameBytes long.
type GuestPath string

// Validate rejects any other path, so no ".." or link in the path's text
// leaves the two directories.
func (p GuestPath) Validate() error {
	s := string(p)

	switch {
	case !canonicalPath(s) || slices.ContainsFunc(strings.Split(s, "/"), func(name string) bool { return len(name) > maxNameBytes }):
	case s == HomeDir || s == WorkspaceDir || strings.HasPrefix(s, HomeDir+"/") || strings.HasPrefix(s, WorkspaceDir+"/"):
		return nil
	}

	return &InvalidError{Field: "path", Reason: "must be a clean absolute path under " + HomeDir + " or " + WorkspaceDir + ", each name at most 255 bytes"}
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
// WorkspaceDir, with the rights of the desktop user. Every use case needs the
// computer Ready, which it never wakes, and fails with ErrConflict otherwise.
// A path that names nothing fails with ErrNotFound; a path whose kind does
// not suit the use case, such as a directory to read, with ErrConflict. No
// use case follows a symbolic link at any component of a path: a link where
// the path needs a directory or a file to read fails with ErrConflict. What
// the desktop user may not read or write fails with ErrForbidden.
type Files interface {
	// ListFiles returns the entries of directory dir, by name. An entry
	// whose name is not UTF-8 is left out, since no GuestPath names it.
	ListFiles(ctx context.Context, p Principal, dir GuestPath) ([]FileEntry, error)

	// OpenFile returns regular file file's entry and a reader of exactly its
	// Size bytes, or of fewer and then an error when the file shrinks while
	// it is read. The caller closes the reader.
	OpenFile(ctx context.Context, p Principal, file GuestPath) (FileEntry, io.ReadCloser, error)

	// UploadFile writes the bytes of r to file, as the desktop user owns
	// it, and returns its entry. It replaces what file names, a link itself
	// rather than what the link names, all at once: an upload that fails
	// leaves file as it was, so more than MaxUploadBytes, which fails with
	// an *InvalidError for field "body", writes nothing, and neither does a
	// read of r that fails. A directory at file, or none at its parent,
	// fails with ErrConflict. UploadFile closes r to stop reading it early,
	// so r's Close must end a Read of it under way.
	UploadFile(ctx context.Context, p Principal, file GuestPath, r io.ReadCloser) (FileEntry, error)
}
