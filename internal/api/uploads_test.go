package api

import (
	"context"
	"encoding/json"
	"io"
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
	etag, err := client.PutUploadPart(context.Background(), srv.URL+"/part", strings.NewReader("bytes"), 5)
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
	if _, err := client.PutUploadPart(context.Background(), srv.URL+"/part", strings.NewReader("bytes"), 5); err == nil {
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
	if _, err := client.PutUploadPart(context.Background(), srv.URL+"/part", strings.NewReader("bytes"), 5); err == nil {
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

// TestStartUploadBodyCarriesRunPurpose pins the wire: purpose "run" reaches
// POST /uploads, and an empty purpose is ABSENT from the body (omitempty).
func TestStartUploadBodyCarriesRunPurpose(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		bodies = append(bodies, m)
		w.Write([]byte(`{"success":true,"data":{"uploadId":"u","partSize":1,"parts":[]}}`))
	}))
	defer srv.Close()
	client := NewAuthed(srv.URL, "aq_sk_test", "team-1")
	if _, err := client.StartUpload(StartUploadRequest{Filename: "a", SizeBytes: 1, ContentType: "x", Purpose: "run"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.StartUpload(StartUploadRequest{Filename: "a", SizeBytes: 1, ContentType: "x"}); err != nil {
		t.Fatal(err)
	}
	if bodies[0]["purpose"] != "run" {
		t.Errorf("run upload body must carry purpose=run, got %v", bodies[0])
	}
	if _, present := bodies[1]["purpose"]; present {
		t.Errorf("empty purpose must be absent from the body, got %v", bodies[1])
	}
}

// TestPutUploadPartSendsContentLengthForASectionReader pins the 411 fix: a
// part read through *io.SectionReader (what run.go passes) must go out with an
// explicit Content-Length and never chunked, because presigned S3/B2 PUTs
// refuse a chunked body with 411 Length Required.
func TestPutUploadPartSendsContentLengthForASectionReader(t *testing.T) {
	var gotLength int64
	var gotTE []string
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotLength = r.ContentLength
		gotTE = r.TransferEncoding
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("ETag", `"abc123"`)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewAuthed(srv.URL, "aq_sk_test", "team-1")
	src := strings.NewReader("0123456789")
	part := io.NewSectionReader(src, 2, 5)
	if _, err := client.PutUploadPart(context.Background(), srv.URL+"/part", part, 5); err != nil {
		t.Fatalf("PutUploadPart: %v", err)
	}
	if gotLength != 5 {
		t.Errorf("Content-Length must be the part size 5, got %d", gotLength)
	}
	if len(gotTE) != 0 {
		t.Errorf("a presigned part PUT must not be chunked, got Transfer-Encoding %v", gotTE)
	}
	if gotBody != "23456" {
		t.Errorf("body must be exactly the section bytes, got %q", gotBody)
	}
}
