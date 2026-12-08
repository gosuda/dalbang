package porttest

import (
	"crypto/rand"
	"errors"
	"slices"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// blobChecks are the contracts of the blob store.
var blobChecks = []check{
	{"BlobsByContent", checkBlobsByContent},
	{"BlobsNotShared", checkBlobsNotShared},
	{"BlobMissingIsNotFound", checkBlobMissingIsNotFound},
}

// checkBlobsByContent: a blob comes back as put, equal bytes share one ref
// and putting them again is no error, and empty bytes are a blob too.
func checkBlobsByContent(t *testing.T, repo port.Repo) {
	ctx := t.Context()
	data := []byte(rand.Text())

	ref, err := repo.PutBlob(ctx, data)
	if err != nil {
		t.Fatalf("PutBlob: %v", err)
	}
	equal(t, "ref of the put", ref, port.BlobRefOf(data))

	if again, err := repo.PutBlob(ctx, slices.Clone(data)); err != nil || again != ref {
		t.Errorf("PutBlob of the same bytes again = %q, %v; want %q", again, err, ref)
	}
	if other := port.BlobRefOf([]byte(rand.Text())); other == ref {
		t.Errorf("different bytes share the ref %q", ref)
	}
	equal(t, "blob", string(readBlob(t, repo, ref)), string(data))
	equal(t, "blob size", blobSize(t, repo, ref), int64(len(data)))

	empty, err := repo.PutBlob(ctx, nil)
	if err != nil {
		t.Fatalf("PutBlob of no bytes: %v", err)
	}
	equal(t, "empty blob", len(readBlob(t, repo, empty)), 0)
	equal(t, "empty blob size", blobSize(t, repo, empty), 0)
}

func blobSize(t *testing.T, repo port.Repo, ref port.BlobRef) int64 {
	t.Helper()

	size, err := repo.BlobSize(t.Context(), ref)
	if err != nil {
		t.Fatalf("BlobSize %s: %v", ref, err)
	}

	return size
}

// checkBlobsNotShared: changing the bytes after a put, or after a read,
// changes nothing stored.
func checkBlobsNotShared(t *testing.T, repo port.Repo) {
	data := []byte(rand.Text())
	want := string(data)

	ref, err := repo.PutBlob(t.Context(), data)
	if err != nil {
		t.Fatalf("PutBlob: %v", err)
	}
	data[0] ^= 0xff
	readBlob(t, repo, ref)[0] ^= 0xff

	equal(t, "blob after changing what was put and read", string(readBlob(t, repo, ref)), want)
}

func readBlob(t *testing.T, repo port.Repo, ref port.BlobRef) []byte {
	t.Helper()

	data, err := repo.Blob(t.Context(), ref)
	if err != nil {
		t.Fatalf("Blob %s: %v", ref, err)
	}

	return data
}

// checkBlobMissingIsNotFound: a ref the store never got names nothing.
func checkBlobMissingIsNotFound(t *testing.T, repo port.Repo) {
	missing := port.BlobRefOf([]byte(rand.Text()))
	if _, err := repo.Blob(t.Context(), missing); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("Blob of a ref never put: error %v, want %v", err, port.ErrNotFound)
	}

	if _, err := repo.BlobSize(t.Context(), missing); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("BlobSize of a ref never put: error %v, want %v", err, port.ErrNotFound)
	}
}
