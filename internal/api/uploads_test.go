package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestPutUploadPartSendsRawPutAndReturnsTheETag pins contract B's part half:
// the presigned PUT goes out bare (no auth headers, no JSON content type)
// and the storage ETag comes back verbatim, because the server's
// completeUploadSchema refuses an empty etag per part.
func TestPutUploadPartSendsRawPutAndReturnsTheETag(t *testing.T) {
	var gotHeaders http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		w.Header().Set("ETag", `"abc123"`)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewAuthed(srv.URL, "aq_sk_test", "team-1")
	etag, err := client.PutUploadPart(context.Background(), srv.URL+"/part", strings.NewReader("bytes"))
	if err != nil {
		t.Fatalf("PutUploadPart: %v", err)
	}
	if etag != `"abc123"` {
		t.Errorf("ETag must pass through verbatim, got %q", etag)
	}
	if gotHeaders.Get("x-api-key") != "" {
		t.Errorf("a presigned part PUT must never carry the caller's x-api-key, got %q", gotHeaders.Get("x-api-key"))
	}
	if gotHeaders.Get("Content-Type") == "application/json" {
		t.Errorf("a presigned part PUT is raw bytes, not JSON")
	}
}

// TestPutUploadPartFailsWithoutAnETag: a part with no ETag can never be
// completed, so it must fail loudly, not sail through to a refused complete.
func TestPutUploadPartFailsWithoutAnETag(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := New(srv.URL)
	if _, err := client.PutUploadPart(context.Background(), srv.URL+"/part", strings.NewReader("bytes")); err == nil {
		t.Fatal("a 200 with no ETag header must be a hard failure")
	}
}

// TestPutUploadPartFailsOnNon200: a presigned URL can expire or refuse a
// part; a non-200 must surface, never decode as success.
func TestPutUploadPartFailsOnNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	client := New(srv.URL)
	if _, err := client.PutUploadPart(context.Background(), srv.URL+"/part", strings.NewReader("bytes")); err == nil {
		t.Fatal("a 403 part PUT must fail")
	}
}

// TestStartUploadDecodesTheMultipartAnswer pins the POST /uploads decode:
// {uploadId, partSize, parts[{partNumber,url}]} out of the success envelope.
func TestStartUploadDecodesTheMultipartAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") == "" {
			t.Error("POST /uploads is a team route and must carry the auth header")
		}
		w.Write([]byte(`{"success":true,"data":{"uploadId":"upl-1","partSize":10,"parts":[{"partNumber":1,"url":"https://s3/p1"},{"partNumber":2,"url":"https://s3/p2"}]}}`))
	}))
	defer srv.Close()

	client := NewAuthed(srv.URL, "aq_sk_test", "team-1")
	started, err := client.StartUpload(StartUploadRequest{Filename: "src.tar.gz", SizeBytes: 20, ContentType: "application/gzip"})
	if err != nil {
		t.Fatalf("StartUpload: %v", err)
	}
	if started.UploadID != "upl-1" || started.PartSize != 10 || len(started.Parts) != 2 || started.Parts[1].PartNumber != 2 {
		t.Errorf("multipart answer decoded wrong: %+v", started)
	}
}
