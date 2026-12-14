package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// Team uploads, backing `aq run --upload` / `aq job run --upload` (the Run
// spec, wire contract B): a folder tarball goes up as one multipart object,
// then POST /jobs names it with upload: {uploadId}. The flow is the same one
// the console's model uploads use: POST /uploads opens it and answers with
// every presigned part URL (the one response body a presigned URL may reach),
// the client PUTs the part bytes straight to storage, and
// POST /uploads/:id/complete closes it after the server HEADs the object.

// StartUploadRequest is the body of POST /uploads. SizeBytes is the EXACT
// size the client will send: the server sizes the presigned parts from it and
// verifies the bucket's own size at complete, so a client claim that disagrees
// with the bytes is refused there, never silently accepted.
type StartUploadRequest struct {
	Filename    string `json:"filename"`
	SizeBytes   int64  `json:"sizeBytes"`
	ContentType string `json:"contentType"`
	// Purpose "run" files the upload under the Run cap (RUN_UPLOAD_MAX_BYTES,
	// 2 GiB) at create and at complete; empty is omitted (ComfyUI cap).
	Purpose string `json:"purpose,omitempty"`
}

// UploadPartURL is one presigned part: its 1-based part number and the URL to
// PUT that part's bytes to. Part URLs are minted per request and carry the
// auth themselves; they must be PUT raw, never through the JSON helpers (and
// never with the caller's x-api-key attached).
type UploadPartURL struct {
	PartNumber int    `json:"partNumber"`
	URL        string `json:"url"`
}

// StartedUpload is the 201 body of POST /uploads. PartSize is the exact byte
// split the server presigned the parts for: the client must send part i as
// bytes [(i-1)*PartSize, min(i*PartSize, size)), or the final PUT fails the
// server's part-size check at complete.
type StartedUpload struct {
	UploadID string          `json:"uploadId"`
	PartSize int64           `json:"partSize"`
	Parts    []UploadPartURL `json:"parts"`
}

// UploadedPart is one completed part as reported back to
// POST /uploads/:id/complete. ETag is the storage response's own ETag header,
// passed verbatim (quoted or not, exactly as received).
type UploadedPart struct {
	PartNumber int    `json:"partNumber"`
	ETag       string `json:"etag"`
}

// CompleteUploadRequest is the body of POST /uploads/:id/complete.
type CompleteUploadRequest struct {
	Parts []UploadedPart `json:"parts"`
}

// CompleteUploadResult is what complete answers: the object's size as the
// BUCKET reports it, never as the client claimed it.
type CompleteUploadResult struct {
	UploadID  string `json:"uploadId"`
	SizeBytes int64  `json:"sizeBytes"`
}

// StartUpload opens a multipart upload for the caller's team.
func (c *Client) StartUpload(req StartUploadRequest) (*StartedUpload, error) {
	var out StartedUpload
	if err := c.postJSON("/uploads", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CompleteUpload closes the upload after every part has been PUT.
func (c *Client) CompleteUpload(uploadID string, req CompleteUploadRequest) (*CompleteUploadResult, error) {
	var out CompleteUploadResult
	if err := c.postJSON("/uploads/"+url.PathEscape(uploadID)+"/complete", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PutUploadPart PUTs one part's bytes to its presigned URL and returns the
// storage response's ETag verbatim. A presigned URL authenticates itself, so
// this deliberately bypasses Client.setAuth: attaching the caller's x-api-key
// to a third-party storage host would leak the key on every part. Status is
// checked here rather than decoded as an envelope: a presigned endpoint never
// speaks the orchestrator's {success,data} shape.
//
// size is the part's exact byte count and is sent as Content-Length. A
// presigned S3/B2 PUT refuses a chunked body with 411 Length Required, and
// net/http only infers a length for *bytes.Buffer, *bytes.Reader and
// *strings.Reader: the *io.SectionReader every real part arrives as went out
// chunked, so every `aq run` folder upload failed on its first part.
func (c *Client) PutUploadPart(ctx context.Context, url string, body io.Reader, size int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, body)
	if err != nil {
		return "", err
	}
	req.ContentLength = size
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("part upload failed (HTTP %d)", resp.StatusCode)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		// Without an etag the part can never be completed (complete requires a
		// non-empty etag per part), so an empty one is a hard failure, not a
		// warning.
		return "", fmt.Errorf("part upload returned no ETag header")
	}
	return etag, nil
}
