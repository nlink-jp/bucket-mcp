// Package store is what the S3 and GCS clients have in common: the facts they
// return, the contract they meet, continuation tokens, and collecting pages
// into one bounded answer (design §4).
package store

import (
	"context"
	"io"
	"time"
)

// Store is one provider. Its errors are *mcptool.Error, already mapped.
type Store interface {
	ListBuckets(ctx context.Context, token string, max int) (BucketPage, error)
	List(ctx context.Context, q ListQuery) (Page, error)
	ListVersions(ctx context.Context, q ListQuery) (Page, error)
	Stat(ctx context.Context, r Ref) (Object, error)
	// Open returns the stored bytes of the version p pins, never
	// decompressed: the range rng, or the whole object when rng is nil. p comes
	// from Stat or from an entry of List.
	Open(ctx context.Context, r Ref, p Pin, rng *Range) (io.ReadCloser, error)
}

// Bucket is one entry of a bucket list.
type Bucket struct {
	Name         string `json:"name"`
	Created      string `json:"created,omitempty"`
	Location     string `json:"location,omitempty"`
	StorageClass string `json:"storage_class,omitempty"`
}

// BucketPage is one upstream page. Unreachable names buckets the provider
// could not answer for; no later page has them.
type BucketPage struct {
	Buckets     []Bucket
	Unreachable []string
	Next        string
}

// ListQuery asks for one upstream page.
type ListQuery struct {
	Bucket, Prefix, Delimiter string
	Token                     string // upstream's own
	Max                       int    // at most PageSize

	// After and Before narrow List to the keys between them, neither included,
	// by bytes; "" is no end. Only without a Delimiter. ListVersions takes
	// neither.
	After, Before string
}

// Entry is one object of a list.
type Entry struct {
	Key          string `json:"key"`
	Size         int64  `json:"size"`
	Updated      string `json:"updated,omitempty"`
	ETag         string `json:"etag,omitempty"`
	Generation   string `json:"generation,omitempty"`
	StorageClass string `json:"storage_class,omitempty"`

	// What Open needs, so that an object of a list can be fetched without a
	// Stat. On S3, Pin.KMS stays false: a list does not say how an object is
	// encrypted.
	Pin    Pin    `json:"-"`
	CRC32C string `json:"-"` // as GCS writes it; "" when there is none
}

// Page is one upstream page, in upstream's order: Entries from List, Versions
// from ListVersions. An empty page may have a Next.
type Page struct {
	Prefixes []string
	Entries  []Entry
	Versions []VersionEntry
	Next     string
}

// VersionEntry is one version of an object. An S3 delete marker has neither
// size, ETag nor storage class.
type VersionEntry struct {
	Key          string `json:"key"`
	Version      string `json:"version"`
	IsLatest     bool   `json:"is_latest"`
	DeleteMarker bool   `json:"delete_marker,omitempty"`
	Size         *int64 `json:"size,omitempty"`
	Updated      string `json:"updated,omitempty"`
	ETag         string `json:"etag,omitempty"`
	Generation   string `json:"generation,omitempty"`
	StorageClass string `json:"storage_class,omitempty"`
}

// Ref names one object. Version is empty for the current one.
type Ref struct {
	Bucket, Key, Version string
}

// Pin holds a read to the content Stat or List saw: S3 uses the ETag, and Version when
// the caller named one; GCS uses Version (the generation). KMS says that the
// content is encrypted with a key of the key service, whose refusal Open can
// then name.
type Pin struct {
	Version, ETag string
	KMS           bool
}

// Object is one object's metadata.
type Object struct {
	Size            int64             `json:"size"`
	Updated         string            `json:"updated,omitempty"`
	Created         string            `json:"created,omitempty"`
	ContentType     string            `json:"content_type,omitempty"`
	ContentEncoding string            `json:"content_encoding,omitempty"`
	ETag            string            `json:"etag,omitempty"`
	Version         string            `json:"version,omitempty"`
	StorageClass    string            `json:"storage_class,omitempty"`
	ArchiveStatus   string            `json:"archive_status,omitempty"`
	Restore         string            `json:"restore,omitempty"`
	Encryption      string            `json:"encryption,omitempty"`
	UserMetadata    map[string]string `json:"user_metadata,omitempty"`

	Pin    Pin    `json:"-"`
	CRC32C string `json:"-"` // as GCS writes it; "" when there is none
}

// Range is Length bytes from Offset. Length is at least 1.
type Range struct {
	Offset, Length int64
}

// Time writes t as results do: UTC, to the second; "" for no time.
func Time(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
