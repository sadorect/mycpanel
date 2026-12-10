package backup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestAWSCLIAgainstOurSigner has the AWS CLI (an independent SigV4
// implementation) talk to the fake server, which accepts a request only if
// our signer computes the same signature. Opt-in: MYCPANEL_TEST_AWSCLI=1.
func TestAWSCLIAgainstOurSigner(t *testing.T) {
	if os.Getenv("MYCPANEL_TEST_AWSCLI") == "" {
		t.Skip("set MYCPANEL_TEST_AWSCLI=1 (needs the aws CLI)")
	}
	f, srv := newFakeS3(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "in.txt")
	os.WriteFile(file, []byte("signed by botocore\n"), 0o600)
	aws := func(args ...string) string {
		cmd := exec.Command("aws", append([]string{"--endpoint-url", srv.URL, "--region", "eu-west-2", "s3api"}, args...)...)
		cmd.Env = append(os.Environ(), "AWS_ACCESS_KEY_ID=AKIDTEST", "AWS_SECRET_ACCESS_KEY=secret/test+key",
			"AWS_CONFIG_FILE=/dev/null", "AWS_SHARED_CREDENTIALS_FILE=/dev/null", "AWS_EC2_METADATA_DISABLED=true", "HOME="+dir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("aws %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	aws("put-object", "--bucket", "bkt", "--key", "srv1/x y/in.txt", "--body", file)
	if string(f.objects["srv1/x y/in.txt"]) != "signed by botocore\n" && !strings.Contains(string(f.objects["srv1/x y/in.txt"]), "signed by botocore") {
		t.Fatalf("stored %q", f.objects["srv1/x y/in.txt"])
	}
	if out := aws("list-objects-v2", "--bucket", "bkt", "--prefix", "srv1/x y/"); !strings.Contains(out, "in.txt") {
		t.Fatalf("list: %s", out)
	}
	aws("get-object", "--bucket", "bkt", "--key", "srv1/x y/in.txt", filepath.Join(dir, "out.txt"))
}
