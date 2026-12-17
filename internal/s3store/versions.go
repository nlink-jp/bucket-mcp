package s3store

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/nlink-jp/bucket-mcp/internal/store"
)

// marker is upstream's two markers in one token.
type marker struct {
	Key     string `json:"k"`
	Version string `json:"v,omitempty"`
}

// versionList is S3's answer to ListObjectVersions. The SDK's reading of it is
// not used: each time a run of Version or of DeleteMarker elements begins, it
// throws away the earlier ones of that kind (service/s3 v1.119.0), and S3 mixes
// the two. Items keeps every element, in order.
type versionList struct {
	XMLName             xml.Name
	Name                string
	IsTruncated         bool
	NextKeyMarker       string
	NextVersionIdMarker string
	CommonPrefixes      []struct{ Prefix string }
	Items               []versionItem `xml:",any"`
}

type versionItem struct {
	XMLName      xml.Name
	Key          *string
	VersionId    string
	IsLatest     bool
	LastModified time.Time
	ETag         string
	Size         *int64
	StorageClass string
}

func (s *Store) ListVersions(ctx context.Context, q store.ListQuery) (store.Page, error) {
	if q.Ranged() {
		return store.Page{}, store.NoRange()
	}
	in := &s3.ListObjectVersionsInput{Bucket: &q.Bucket, MaxKeys: aws.Int32(int32(q.Max)), EncodingType: types.EncodingTypeUrl}
	if q.Prefix != "" {
		in.Prefix = &q.Prefix
	}
	if q.Delimiter != "" {
		in.Delimiter = &q.Delimiter
	}
	if q.Token != "" {
		var m marker
		if json.Unmarshal([]byte(q.Token), &m) != nil || m.Key == "" {
			return store.Page{}, store.BadToken()
		}
		in.KeyMarker, in.VersionIdMarker = &m.Key, version(m.Version)
	}
	var body []byte
	rctx, done, whole := s.whole(ctx, &body)
	defer done()
	if err := s.inBucket(ctx, q.Bucket, op{permission: "s3:ListBucketVersions"}, func(c *s3.Client) error {
		_, err := c.ListObjectVersions(rctx, in, whole)
		return err
	}); err != nil {
		return store.Page{}, err
	}
	var out versionList
	if xml.Unmarshal(body, &out) != nil || out.XMLName.Local != "ListVersionsResult" || out.Name != q.Bucket {
		return store.Page{}, unexpected("S3 answered with something that is not this bucket's list")
	}
	var page store.Page
	if out.IsTruncated {
		key, err := decode(&out.NextKeyMarker)
		if err != nil {
			return store.Page{}, err
		}
		if key == "" {
			return store.Page{}, unexpected("S3 cut the list without saying how to continue")
		}
		b, _ := json.Marshal(marker{key, out.NextVersionIdMarker}) // cannot fail: two strings
		page.Next = string(b)
	}
	for _, p := range out.CommonPrefixes {
		name, err := decode(&p.Prefix)
		if err != nil {
			return store.Page{}, err
		}
		page.Prefixes = append(page.Prefixes, name)
	}
	for _, it := range out.Items {
		isMarker := it.XMLName.Local == "DeleteMarker"
		if !isMarker && it.XMLName.Local != "Version" {
			continue // Prefix, MaxKeys and the like
		}
		if it.Key == nil || (!isMarker && it.Size == nil) {
			return store.Page{}, unexpected("S3 answered without an object's key or size")
		}
		key, err := decode(it.Key)
		if err != nil {
			return store.Page{}, err
		}
		e := store.VersionEntry{Key: key, Version: it.VersionId, IsLatest: it.IsLatest, DeleteMarker: isMarker, Updated: store.Time(it.LastModified)}
		if !isMarker {
			e.Size, e.ETag, e.StorageClass = it.Size, etag(&it.ETag), it.StorageClass
		}
		page.Versions = append(page.Versions, e)
	}
	return page, nil
}
