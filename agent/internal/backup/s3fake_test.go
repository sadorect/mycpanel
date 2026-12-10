package backup

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeS3 is an in-memory S3 that checks every request's signature.
type fakeS3 struct {
	mu       sync.Mutex
	objects  map[string][]byte
	uploads  map[string]map[int][]byte
	aborted  int
	pageSize int
	failPut  string // key whose PUT fails
	sse      []string
	t        *testing.T
}

func newFakeS3(t *testing.T) (*fakeS3, *httptest.Server) {
	f := &fakeS3{objects: map[string][]byte{}, uploads: map[string]map[int][]byte{}, pageSize: 2, t: t}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeS3) verify(r *http.Request, body []byte) bool {
	auth := r.Header.Get("Authorization")
	i := strings.Index(auth, "SignedHeaders=")
	j := strings.Index(auth, ", Signature=")
	if i < 0 || j < 0 {
		return false
	}
	signed := strings.Split(auth[i+len("SignedHeaders="):j], ";")
	payload := r.Header.Get("x-amz-content-sha256")
	if payload != "UNSIGNED-PAYLOAD" && !strings.HasPrefix(payload, "STREAMING-") && payload != sha256Hex(body) {
		return false
	}
	t, err := time.Parse("20060102T150405Z", r.Header.Get("x-amz-date"))
	if err != nil {
		return false
	}
	cred := strings.Split(strings.TrimPrefix(auth[:i], "AWS4-HMAC-SHA256 Credential="), "/")
	if len(cred) < 5 {
		return false
	}
	req, _ := http.NewRequest(r.Method, "http://"+r.Host+r.URL.RequestURI(), nil)
	for _, h := range signed {
		if h != "host" && h != "x-amz-date" && h != "x-amz-content-sha256" {
			req.Header[http.CanonicalHeaderKey(h)] = r.Header.Values(h)
		}
	}
	Sign(req, "AKIDTEST", "secret/test+key", cred[2], "s3", payload, t)
	return req.Header.Get("Authorization") == auth
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if !f.verify(r, body) {
		w.WriteHeader(403)
		fmt.Fprint(w, "<Error><Code>SignatureDoesNotMatch</Code><Message>bad signature</Message></Error>")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// path style: /bucket/key
	key := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)
	k := ""
	if len(key) == 2 {
		k = key[1]
	}
	q := r.URL.Query()
	if s := r.Header.Get("x-amz-server-side-encryption"); s != "" {
		f.sse = append(f.sse, s)
	}
	switch {
	case r.Method == "GET" && q.Get("list-type") == "2":
		var keys []string
		for o := range f.objects {
			if strings.HasPrefix(o, q.Get("prefix")) {
				keys = append(keys, o)
			}
		}
		sort.Strings(keys)
		start, _ := strconv.Atoi(q.Get("continuation-token"))
		end := start + f.pageSize
		if end > len(keys) {
			end = len(keys)
		}
		fmt.Fprint(w, "<ListBucketResult>")
		for _, o := range keys[start:end] {
			fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>%d</Size></Contents>", o, len(f.objects[o]))
		}
		if end < len(keys) {
			fmt.Fprintf(w, "<IsTruncated>true</IsTruncated><NextContinuationToken>%d</NextContinuationToken>", end)
		}
		fmt.Fprint(w, "</ListBucketResult>")
	case r.Method == "POST" && q.Has("uploads"):
		id := fmt.Sprintf("up%d", len(f.uploads)+1)
		f.uploads[id] = map[int][]byte{}
		fmt.Fprintf(w, "<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>", id)
	case r.Method == "PUT" && q.Has("partNumber"):
		if k == f.failPut {
			w.WriteHeader(500)
			fmt.Fprint(w, "<Error><Code>InternalError</Code></Error>")
			return
		}
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.uploads[q.Get("uploadId")][n] = body
		w.Header().Set("ETag", fmt.Sprintf(`"etag%d"`, n))
	case r.Method == "POST" && q.Has("uploadId"):
		var c struct {
			Parts []struct{ PartNumber int } `xml:"Part"`
		}
		xml.Unmarshal(body, &c)
		var all []byte
		for _, p := range c.Parts {
			all = append(all, f.uploads[q.Get("uploadId")][p.PartNumber]...)
		}
		f.objects[k] = all
		delete(f.uploads, q.Get("uploadId"))
		fmt.Fprint(w, "<CompleteMultipartUploadResult/>")
	case r.Method == "DELETE" && q.Has("uploadId"):
		delete(f.uploads, q.Get("uploadId"))
		f.aborted++
		w.WriteHeader(204)
	case r.Method == "PUT":
		if k == f.failPut {
			w.WriteHeader(500)
			return
		}
		f.objects[k] = body
	case r.Method == "GET":
		b, ok := f.objects[k]
		if !ok {
			w.WriteHeader(404)
			fmt.Fprint(w, "<Error><Code>NoSuchKey</Code><Message>The specified key does not exist.</Message></Error>")
			return
		}
		w.Write(b)
	case r.Method == "DELETE":
		delete(f.objects, k)
		w.WriteHeader(204)
	default:
		w.WriteHeader(400)
	}
}

func testS3(srv *httptest.Server) *S3 {
	c := NewS3(S3Config{Endpoint: srv.URL, Region: "eu-west-2", Bucket: "bkt", Prefix: "srv1", AccessKey: "AKIDTEST", SecretKey: "secret/test+key", PathStyle: true, SSE: true})
	c.PartSize = 1 << 20
	return c
}
