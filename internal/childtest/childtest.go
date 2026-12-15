// Package childtest runs a test in a child process whose home directory is
// temporary (design §11). The AWS SDK fixes its default credential paths when
// its package is initialised, so changing HOME inside a test is too late: the
// test would open the developer's real files.
//
// The child also has no way out: its proxy does not exist, and only loopback
// addresses go around a proxy. A profile's endpoint_url does not cover SSO and
// STS, so a test that forgets one would otherwise reach the real AWS.
package childtest

import (
	"os"
	"os/exec"
	"testing"
)

const marker = "BUCKET_MCP_TEST_CHILD"

// Home reports the temporary home when the test is running in the child. In
// the parent it runs the child with env added, passes on its verdict, and
// returns "": the test must then return.
//
//	home := childtest.Home(t, "AWS_PROFILE=other")
//	if home == "" {
//		return
//	}
func Home(t *testing.T, env ...string) string {
	t.Helper()
	if os.Getenv(marker) == t.Name() {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		return home
	}
	home := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = []string{
		marker + "=" + t.Name(), "HOME=" + home, "USERPROFILE=" + home, "APPDATA=" + home,
		"HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1",
		"PATH=" + os.Getenv("PATH"), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT"), "TMPDIR=" + os.Getenv("TMPDIR"),
	}
	cmd.Env = append(cmd.Env, env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("in the child process: %v\n%s", err, out)
	}
	return ""
}
