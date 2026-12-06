package s3

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeS3 answers the requests a blob move makes and records the ones that copy.
type fakeS3 struct {
	size int64

	mu       sync.Mutex
	requests []string
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Has("prefix"):
		key := r.URL.Query().Get("prefix")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult><Name>bucket</Name><Prefix>%s</Prefix><MaxKeys>1</MaxKeys><IsTruncated>false</IsTruncated>
<Contents><Key>%s</Key><LastModified>2026-01-01T00:00:00.000Z</LastModified><ETag>"e"</ETag><Size>%d</Size><StorageClass>STANDARD</StorageClass></Contents>
</ListBucketResult>`, key, key, f.size)
	case r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "" && r.URL.Query().Has("uploadId"):
		f.requests = append(f.requests, "UploadPartCopy")
		fmt.Fprint(w, `<CopyPartResult><ETag>"p"</ETag><LastModified>2026-01-01T00:00:00.000Z</LastModified></CopyPartResult>`)
	case r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "":
		f.requests = append(f.requests, "CopyObject")
		fmt.Fprint(w, `<CopyObjectResult><ETag>"c"</ETag><LastModified>2026-01-01T00:00:00.000Z</LastModified></CopyObjectResult>`)
	case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
		f.requests = append(f.requests, "CreateMultipartUpload")
		fmt.Fprint(w, `<InitiateMultipartUploadResult><Bucket>bucket</Bucket><Key>k</Key><UploadId>u</UploadId></InitiateMultipartUploadResult>`)
	case r.Method == http.MethodPost && r.URL.Query().Has("uploadId"):
		f.requests = append(f.requests, "CompleteMultipartUpload")
		fmt.Fprint(w, `<CompleteMultipartUploadResult><Bucket>bucket</Bucket><Key>k</Key><ETag>"m"</ETag></CompleteMultipartUploadResult>`)
	default:
		http.Error(w, r.Method+" "+r.URL.String(), http.StatusNotImplemented)
	}
}

func copyThroughFake(t *testing.T, threshold string, size int64) []string {
	t.Helper()
	fake := &fakeS3{size: size}
	server := httptest.NewServer(fake)
	defer server.Close()
	d, err := FromParameters(map[string]interface{}{
		"accesskey":                  "a",
		"secretkey":                  "s",
		"region":                     "us-east-1",
		"bucket":                     "bucket",
		"regionendpoint":             server.URL,
		"multipartcopythresholdsize": threshold,
		"multipartcopychunksize":     fmt.Sprint(1 << 30),
	})
	if err != nil {
		t.Fatalf("multipartcopythresholdsize %s: %v", threshold, err)
	}
	if err := d.StorageDriver.(*driver).copy(context.Background(), "/uploads/data", "/blobs/data"); err != nil {
		t.Fatalf("copy: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return append([]string(nil), fake.requests...)
}

// A backend that copies an object of any size server-side (SeaweedFS links
// the chunks) is given every blob move as one CopyObject, whatever its size.
func TestAppmanaBlobsAboveFiveGiBMoveWithOneCopyObject(t *testing.T) {
	const eightGiB = 8 << 30
	got := copyThroughFake(t, "9223372036854775807", eightGiB)
	if strings.Join(got, ",") != "CopyObject" {
		t.Fatalf("an 8 GiB blob under the threshold was moved with %v, want one CopyObject", got)
	}
}

// Above the threshold the move is still the multipart copy.
func TestAppmanaBlobsAboveTheThresholdStillUseMultipartCopy(t *testing.T) {
	got := copyThroughFake(t, fmt.Sprint(5<<30), 6<<30)
	want := "CreateMultipartUpload,UploadPartCopy,UploadPartCopy,UploadPartCopy,UploadPartCopy,UploadPartCopy,UploadPartCopy,CompleteMultipartUpload"
	if strings.Join(got, ",") != want {
		t.Fatalf("a 6 GiB blob over a 5 GiB threshold was moved with %v, want %s", got, want)
	}
}
