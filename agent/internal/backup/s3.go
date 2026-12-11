package backup

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/sigv4"
)

// S3Config is an S3 (or S3-compatible: MinIO, Backblaze B2, Wasabi,
// Cloudflare R2...) bucket for off-site backups.
type S3Config struct {
	// Endpoint is https://s3.REGION.amazonaws.com when empty.
	Endpoint  string `json:"endpoint,omitempty"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix,omitempty"` // e.g. "mycpanel/server1"
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key,omitempty"`
	// PathStyle addresses the bucket as ENDPOINT/BUCKET (MinIO and most
	// self-hosted servers) instead of BUCKET.ENDPOINT.
	PathStyle bool `json:"path_style,omitempty"`
	// SSE asks the provider to encrypt objects at rest (AES256).
	SSE bool `json:"sse,omitempty"`
}

var (
	bucketRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionRe = regexp.MustCompile(`^[a-z0-9-]{2,32}$`)
	prefixRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{0,200}$`)
	keyRe    = regexp.MustCompile(`^[\x21-\x7e]{3,128}$`)
)

// Validate checks the configuration; secret may be empty only when keeping
// an existing one (the caller fills it in first).
func (c S3Config) Validate() error {
	switch {
	case !bucketRe.MatchString(c.Bucket) || strings.Contains(c.Bucket, ".."):
		return fmt.Errorf("bucket %q is not a valid bucket name", c.Bucket)
	case !regionRe.MatchString(c.Region):
		return fmt.Errorf("region %q is not valid (e.g. eu-west-2, or auto for R2)", c.Region)
	case !prefixRe.MatchString(c.Prefix) || strings.HasPrefix(c.Prefix, "/") || strings.Contains(c.Prefix, ".."):
		return fmt.Errorf("prefix %q: letters, digits, . _ - and / only, no leading / or ..", c.Prefix)
	case !keyRe.MatchString(c.AccessKey):
		return errors.New("access key is missing or not valid")
	case !keyRe.MatchString(c.SecretKey):
		return errors.New("secret key is missing or not valid")
	}
	if c.Endpoint != "" {
		u, err := url.Parse(c.Endpoint)
		if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
			return fmt.Errorf("endpoint %q must be a URL like https://s3.example.com", c.Endpoint)
		}
		local := u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1"
		if u.Scheme != "https" && !(u.Scheme == "http" && local) {
			return errors.New("endpoint must use https (plain http only for a local test server)")
		}
	}
	return nil
}

// Redacted is safe to return over the API.
func (c S3Config) Redacted() S3Config {
	c.SecretKey = ""
	if len(c.AccessKey) > 8 {
		c.AccessKey = c.AccessKey[:4] + strings.Repeat("*", len(c.AccessKey)-8) + c.AccessKey[len(c.AccessKey)-4:]
	}
	return c
}

// S3 is a minimal S3 client (Signature Version 4): what backups need and
// nothing else, with no dependencies.
type S3 struct {
	Cfg  S3Config
	HTTP *http.Client
	Now  func() time.Time
	// PartSize is the multipart chunk; files up to it are one PUT.
	PartSize int64
}

const defaultPartSize = 32 << 20

func NewS3(cfg S3Config) *S3 {
	return &S3{Cfg: cfg, HTTP: &http.Client{Timeout: 30 * time.Minute}}
}

func (c *S3) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *S3) endpoint() *url.URL {
	e := c.Cfg.Endpoint
	if e == "" {
		e = "https://s3." + c.Cfg.Region + ".amazonaws.com"
	}
	u, _ := url.Parse(strings.TrimSuffix(e, "/"))
	return u
}

// key prefixes name with the configured prefix.
func (c *S3) key(name string) string {
	if p := strings.Trim(c.Cfg.Prefix, "/"); p != "" {
		return p + "/" + name
	}
	return name
}

func (c *S3) objectURL(key string, q url.Values) *url.URL {
	u := c.endpoint()
	// dotted bucket names break virtual-hosted TLS certificates
	if c.Cfg.PathStyle || strings.Contains(c.Cfg.Bucket, ".") {
		u.Path = "/" + c.Cfg.Bucket + "/" + key
	} else {
		u.Host = c.Cfg.Bucket + "." + u.Host
		u.Path = "/" + key
	}
	if q != nil {
		u.RawQuery = canonicalQuery(q)
	}
	return u
}

// SigV4 lives in its own package (Route 53 signs with it too).
var (
	uriEncode      = sigv4.URIEncode
	canonicalQuery = sigv4.CanonicalQuery
	sha256Hex      = sigv4.SHA256Hex
)

// Sign adds SigV4 headers to req (see sigv4.Sign).
func Sign(req *http.Request, accessKey, secretKey, region, service, payloadHash string, t time.Time) {
	sigv4.Sign(req, accessKey, secretKey, region, service, payloadHash, t)
}

// S3Error is an error response from the provider.
type S3Error struct {
	Op, Key, Code, Message string
	Status                 int
}

func (e *S3Error) Error() string {
	msg := e.Code
	if e.Message != "" {
		msg += ": " + e.Message
	}
	if msg == "" {
		msg = "HTTP " + strconv.Itoa(e.Status)
	}
	return fmt.Sprintf("S3 %s %s: %s", e.Op, e.Key, msg)
}

func (c *S3) do(ctx context.Context, method, key string, q url.Values, body []byte, extra http.Header) (*http.Response, error) {
	u := c.objectURL(key, q)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.ContentLength = int64(len(body))
	for k, v := range extra {
		req.Header[k] = v
	}
	Sign(req, c.Cfg.AccessKey, c.Cfg.SecretKey, c.Cfg.Region, "s3", sha256Hex(body), c.now())
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("S3 %s %s: %w", method, key, err)
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		var e struct {
			Code    string `xml:"Code"`
			Message string `xml:"Message"`
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = xml.Unmarshal(b, &e)
		return nil, &S3Error{Op: method, Key: key, Code: e.Code, Message: e.Message, Status: resp.StatusCode}
	}
	return resp, nil
}

func (c *S3) sse() http.Header {
	h := http.Header{}
	if c.Cfg.SSE {
		h.Set("x-amz-server-side-encryption", "AES256")
	}
	return h
}

// PutFile uploads a local file to name; big files go in parts, so memory
// use stays at one part whatever the size.
func (c *S3) PutFile(ctx context.Context, name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	part := c.PartSize
	if part <= 0 {
		part = defaultPartSize
	}
	// S3 allows at most 10,000 parts
	if min := fi.Size()/9000 + 1; part < min {
		part = min
	}
	key := c.key(name)
	if fi.Size() <= part {
		b, err := io.ReadAll(f)
		if err != nil {
			return err
		}
		resp, err := c.do(ctx, http.MethodPut, key, nil, b, c.sse())
		if err != nil {
			return err
		}
		resp.Body.Close()
		return nil
	}
	return c.multipart(ctx, key, f, part)
}

func (c *S3) multipart(ctx context.Context, key string, r io.Reader, part int64) (err error) {
	resp, err := c.do(ctx, http.MethodPost, key, url.Values{"uploads": {""}}, nil, c.sse())
	if err != nil {
		return err
	}
	var init struct {
		UploadID string `xml:"UploadId"`
	}
	err = xml.NewDecoder(resp.Body).Decode(&init)
	resp.Body.Close()
	if err != nil || init.UploadID == "" {
		return fmt.Errorf("S3 multipart upload of %s: no upload id (%v)", key, err)
	}
	defer func() {
		if err != nil {
			// abort, or the provider keeps (and bills) the parts
			if r, aerr := c.do(context.Background(), http.MethodDelete, key, url.Values{"uploadId": {init.UploadID}}, nil, nil); aerr == nil {
				r.Body.Close()
			}
		}
	}()
	type done struct {
		PartNumber int    `xml:"PartNumber"`
		ETag       string `xml:"ETag"`
	}
	var parts []done
	buf := make([]byte, part)
	for n := 1; ; n++ {
		k, rerr := io.ReadFull(r, buf)
		if k > 0 {
			resp, err := c.do(ctx, http.MethodPut, key, url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {init.UploadID}}, buf[:k], nil)
			if err != nil {
				return err
			}
			resp.Body.Close()
			parts = append(parts, done{n, resp.Header.Get("ETag")})
		}
		if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	body, _ := xml.Marshal(struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Parts   []done   `xml:"Part"`
	}{Parts: parts})
	resp, err = c.do(ctx, http.MethodPost, key, url.Values{"uploadId": {init.UploadID}}, body, http.Header{"Content-Type": {"application/xml"}})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// S3 can report a failed completion with 200 and an Error body
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if bytes.Contains(b, []byte("<Error>")) {
		var e struct {
			Code    string `xml:"Code"`
			Message string `xml:"Message"`
		}
		_ = xml.Unmarshal(b, &e)
		return &S3Error{Op: "CompleteMultipartUpload", Key: key, Code: e.Code, Message: e.Message, Status: 200}
	}
	return nil
}

// Get streams object name to w.
func (c *S3) Get(ctx context.Context, name string, w io.Writer) error {
	resp, err := c.do(ctx, http.MethodGet, c.key(name), nil, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(w, resp.Body)
	return err
}

// Object is one listed object, its name relative to the prefix.
type Object struct {
	Name string
	Size int64
}

// List returns every object whose name starts with prefix.
func (c *S3) List(ctx context.Context, prefix string) ([]Object, error) {
	var out []Object
	base := c.key("")
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {c.key(prefix)}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		resp, err := c.do(ctx, http.MethodGet, "", q, nil, nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			Contents []struct {
				Key  string `xml:"Key"`
				Size int64  `xml:"Size"`
			} `xml:"Contents"`
			IsTruncated bool   `xml:"IsTruncated"`
			Next        string `xml:"NextContinuationToken"`
		}
		err = xml.NewDecoder(resp.Body).Decode(&page)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("S3 list %s: %w", prefix, err)
		}
		for _, o := range page.Contents {
			out = append(out, Object{Name: strings.TrimPrefix(o.Key, base), Size: o.Size})
		}
		if !page.IsTruncated || page.Next == "" {
			return out, nil
		}
		token = page.Next
	}
}

func (c *S3) Delete(ctx context.Context, name string) error {
	resp, err := c.do(ctx, http.MethodDelete, c.key(name), nil, nil, nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// Check proves the credentials can write, read, list and delete under the
// prefix, so a broken destination is found when it is saved, not at 3 am.
func (c *S3) Check(ctx context.Context) error {
	name := ".mycpanel-check-" + strconv.FormatInt(c.now().UnixNano(), 36)
	tmp, err := os.CreateTemp("", "mycpanel-s3-check")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	tmp.WriteString("mycpanel destination check\n")
	tmp.Close()
	if err := c.PutFile(ctx, name, tmp.Name()); err != nil {
		return err
	}
	defer c.Delete(context.Background(), name)
	var b bytes.Buffer
	if err := c.Get(ctx, name, &b); err != nil {
		return err
	}
	if b.String() != "mycpanel destination check\n" {
		return errors.New("S3 check: the object read back differs from what was written")
	}
	if _, err := c.List(ctx, name); err != nil {
		return err
	}
	return c.Delete(ctx, name)
}
