package backup

import (
	"bytes"
	"context"
	"errors"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Examples from the Amazon S3 SigV4 documentation ("Signature calculation
// examples"), with its published signatures.
func TestSignMatchesAWSExamples(t *testing.T) {
	when := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	empty := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	cases := []struct{ url, sig string }{
		{"https://examplebucket.s3.amazonaws.com/test.txt", "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"},
		{"https://examplebucket.s3.amazonaws.com/?max-keys=2&prefix=J", "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7"},
	}
	for i, c := range cases {
		req, _ := http.NewRequest("GET", c.url, nil)
		if i == 0 {
			req.Header.Set("Range", "bytes=0-9")
		}
		Sign(req, "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1", "s3", empty, when)
		if !strings.HasSuffix(req.Header.Get("Authorization"), "Signature="+c.sig) {
			t.Errorf("%s:\n%s", c.url, req.Header.Get("Authorization"))
		}
	}
}

func TestS3RoundTrip(t *testing.T) {
	f, srv := newFakeS3(t)
	c := testS3(srv)
	ctx := context.Background()
	dir := t.TempDir()
	small := filepath.Join(dir, "small")
	os.WriteFile(small, []byte("hello"), 0o600)
	big := filepath.Join(dir, "big")
	data := make([]byte, 3<<20+12345) // 4 parts of 1 MiB
	rand.New(rand.NewSource(1)).Read(data)
	os.WriteFile(big, data, 0o600)

	if err := c.PutFile(ctx, "a.com/1/small", small); err != nil {
		t.Fatal(err)
	}
	if err := c.PutFile(ctx, "a.com/1/big", big); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.objects["srv1/a.com/1/big"], data) {
		t.Fatal("multipart upload reassembled wrongly")
	}
	if len(f.sse) == 0 {
		t.Error("server-side encryption header not sent")
	}
	var got bytes.Buffer
	if err := c.Get(ctx, "a.com/1/big", &got); err != nil || !bytes.Equal(got.Bytes(), data) {
		t.Fatalf("get: %v", err)
	}
	c.PutFile(ctx, "a.com/2/small", small)
	c.PutFile(ctx, "b.com/1/small", small)
	objs, err := c.List(ctx, "a.com/") // 3 objects, pages of 2
	if err != nil || len(objs) != 3 || objs[0].Name != "a.com/1/big" || objs[0].Size != int64(len(data)) {
		t.Fatalf("list: %+v %v", objs, err)
	}
	if err := c.Delete(ctx, "a.com/1/small"); err != nil {
		t.Fatal(err)
	}
	var se *S3Error
	if err := c.Get(ctx, "a.com/1/small", &got); !errors.As(err, &se) || se.Code != "NoSuchKey" {
		t.Errorf("missing object: %v", err)
	}
	if err := c.Check(ctx); err != nil {
		t.Errorf("check: %v", err)
	}

	// a failed part aborts the upload
	f.failPut = "srv1/x/big"
	if err := c.PutFile(ctx, "x/big", big); err == nil || f.aborted != 1 || len(f.uploads) != 0 {
		t.Errorf("failed multipart: %v aborted=%d open=%d", err, f.aborted, len(f.uploads))
	}

	c.Cfg.SecretKey = "wrong-secret-key"
	if err := c.Check(ctx); !errors.As(err, &se) || se.Code != "SignatureDoesNotMatch" {
		t.Errorf("bad credentials: %v", err)
	}
}

func TestS3ConfigValidation(t *testing.T) {
	good := S3Config{Region: "eu-west-2", Bucket: "my-backups", AccessKey: "AKIA1234567890", SecretKey: "abcdefghijklmnop"}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mod := range []func(*S3Config){
		func(c *S3Config) { c.Bucket = "My_Bucket" },
		func(c *S3Config) { c.Region = "EU WEST" },
		func(c *S3Config) { c.Prefix = "/abs" },
		func(c *S3Config) { c.Prefix = "a/../b" },
		func(c *S3Config) { c.Endpoint = "http://s3.example.com" },
		func(c *S3Config) { c.Endpoint = "https://s3.example.com/path?x" },
		func(c *S3Config) { c.SecretKey = "" },
	} {
		c := good
		mod(&c)
		if c.Validate() == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	c := good
	c.Endpoint = "http://127.0.0.1:9000"
	if c.Validate() != nil {
		t.Error("local http endpoint must be allowed for testing")
	}
	if r := good.Redacted(); r.SecretKey != "" || r.AccessKey != "AKIA******7890" {
		t.Errorf("redacted %+v", r)
	}
}
