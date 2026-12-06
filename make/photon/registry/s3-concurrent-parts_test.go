package s3

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// partsS3 answers a multipart upload, holding each part for a while so
// concurrent parts overlap, and reassembles the object the upload completes.
type partsS3 struct {
	delay  time.Duration
	failAt int

	mu        sync.Mutex
	uploading int
	peak      int
	parts     map[int][]byte
	completed []int
	object    []byte
	aborted   bool
}

func (f *partsS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	switch {
	case r.Method == http.MethodPost && query.Has("uploads"):
		fmt.Fprint(w, `<InitiateMultipartUploadResult><Bucket>bucket</Bucket><Key>k</Key><UploadId>u</UploadId></InitiateMultipartUploadResult>`)
	case r.Method == http.MethodPut && query.Has("partNumber"):
		number, _ := strconv.Atoi(query.Get("partNumber"))
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.uploading++
		if f.uploading > f.peak {
			f.peak = f.uploading
		}
		f.mu.Unlock()
		time.Sleep(f.delay)
		f.mu.Lock()
		f.uploading--
		if number == f.failAt {
			f.mu.Unlock()
			http.Error(w, `<Error><Code>InternalError</Code><Message>part refused</Message></Error>`, http.StatusInternalServerError)
			return
		}
		f.parts[number] = body
		f.mu.Unlock()
		w.Header().Set("ETag", fmt.Sprintf(`"p%d"`, number))
	case r.Method == http.MethodPost && query.Has("uploadId"):
		var request struct {
			Parts []struct {
				PartNumber int
			} `xml:"Part"`
		}
		if err := xml.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		for _, part := range request.Parts {
			f.completed = append(f.completed, part.PartNumber)
			f.object = append(f.object, f.parts[part.PartNumber]...)
		}
		f.mu.Unlock()
		fmt.Fprint(w, `<CompleteMultipartUploadResult><Bucket>bucket</Bucket><Key>k</Key><ETag>"m"</ETag></CompleteMultipartUploadResult>`)
	case r.Method == http.MethodDelete && query.Has("uploadId"):
		f.mu.Lock()
		f.aborted = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, r.Method+" "+r.URL.String(), http.StatusNotImplemented)
	}
}

func newPartsDriver(t *testing.T, fake *partsS3, concurrency string) *Driver {
	t.Helper()
	fake.parts = map[int][]byte{}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	parameters := map[string]interface{}{
		"accesskey":      "a",
		"secretkey":      "s",
		"region":         "us-east-1",
		"bucket":         "bucket",
		"regionendpoint": server.URL,
		"chunksize":      fmt.Sprint(minChunkSize),
	}
	if concurrency != "" {
		parameters["multipartuploadmaxconcurrency"] = concurrency
	}
	d, err := FromParameters(parameters)
	if err != nil {
		t.Fatalf("FromParameters: %v", err)
	}
	return d
}

// writeBlob streams data into a new upload in 64 KiB writes, as the registry
// copies a request body.
func writeBlob(t *testing.T, d *Driver, data []byte) (interface {
	Commit() error
	Close() error
	Cancel() error
}, error) {
	t.Helper()
	fw, err := d.Writer(context.Background(), "/blob", false)
	if err != nil {
		t.Fatalf("Writer: %v", err)
	}
	for rest := data; len(rest) > 0; {
		n := 64 << 10
		if n > len(rest) {
			n = len(rest)
		}
		if _, err := fw.Write(rest[:n]); err != nil {
			return fw, err
		}
		rest = rest[n:]
	}
	return fw, nil
}

func randomBlob(t *testing.T, size int) []byte {
	t.Helper()
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	return data
}

// With multipartuploadmaxconcurrency the writer keeps that many parts
// uploading while it reads on, and the completed object is byte-identical.
func TestAppmanaUploadPartsConcurrently(t *testing.T) {
	// Long enough that signing a part, slow under -race, ends inside it.
	fake := &partsS3{delay: time.Second}
	d := newPartsDriver(t, fake, "4")
	data := randomBlob(t, 12*minChunkSize+1<<20)
	fw, err := writeBlob(t, d, data)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := fw.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if fake.peak != 4 {
		t.Errorf("%d parts uploaded at once, want 4", fake.peak)
	}
	want := "1,2,3,4,5,6,7,8,9,10,11,12"
	if got := strings.Trim(strings.Join(strings.Fields(fmt.Sprint(fake.completed)), ","), "[]"); got != want {
		t.Errorf("completed parts %s, want %s", got, want)
	}
	for number := 1; number < 12; number++ {
		if len(fake.parts[number]) != minChunkSize {
			t.Errorf("part %d is %d bytes, want %d", number, len(fake.parts[number]), minChunkSize)
		}
	}
	if !bytes.Equal(fake.object, data) {
		t.Errorf("completed object differs from the bytes written (%d against %d bytes)", len(fake.object), len(data))
	}
}

// Without the parameter the writer uploads one part at a time, as upstream.
func TestAppmanaUploadPartsOneAtATimeByDefault(t *testing.T) {
	fake := &partsS3{delay: 50 * time.Millisecond}
	d := newPartsDriver(t, fake, "")
	data := randomBlob(t, 6*minChunkSize)
	fw, err := writeBlob(t, d, data)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := fw.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if fake.peak != 1 {
		t.Errorf("%d parts uploaded at once, want 1", fake.peak)
	}
	if !bytes.Equal(fake.object, data) {
		t.Errorf("completed object differs from the bytes written")
	}
}

// Close ends a request of a resumable upload; the next request lists the
// parts, so every part must have landed when Close returns.
func TestAppmanaCloseWaitsForUploadingParts(t *testing.T) {
	fake := &partsS3{delay: 200 * time.Millisecond}
	d := newPartsDriver(t, fake, "4")
	fw, err := writeBlob(t, d, randomBlob(t, 8*minChunkSize))
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := fw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.uploading != 0 || len(fake.parts) != 8 {
		t.Errorf("Close returned with %d parts uploading and %d landed, want 0 and 8", fake.uploading, len(fake.parts))
	}
}

// A part that fails fails the upload: no later Write or Commit succeeds, and
// Commit does not complete an object with a part missing.
func TestAppmanaFailedPartFailsTheUpload(t *testing.T) {
	fake := &partsS3{delay: 50 * time.Millisecond, failAt: 3}
	d := newPartsDriver(t, fake, "4")
	fw, writeErr := writeBlob(t, d, randomBlob(t, 10*minChunkSize))
	commitErr := fw.Commit()
	if writeErr == nil && commitErr == nil {
		t.Fatal("the upload succeeded with part 3 refused")
	}
	if len(fake.completed) != 0 {
		t.Errorf("completed an object from parts %v with part 3 refused", fake.completed)
	}
}

func TestAppmanaUploadConcurrencyMustBePositive(t *testing.T) {
	_, err := FromParameters(map[string]interface{}{
		"accesskey":                     "a",
		"secretkey":                     "s",
		"region":                        "us-east-1",
		"bucket":                        "bucket",
		"regionendpoint":                "http://127.0.0.1:1",
		"multipartuploadmaxconcurrency": "0",
	})
	if err == nil {
		t.Fatal("multipartuploadmaxconcurrency 0 accepted")
	}
}
