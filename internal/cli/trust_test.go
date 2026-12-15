package cli

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func testKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// keyEnv is an env whose ssh -G points at a test known_hosts that has
// oldKey for rekeyed.test, while the server now offers newKey.
func keyEnv(t *testing.T) (e *env, known string, oldKey, newKey ssh.PublicKey) {
	e = newEnv(t)
	e.ok("add", "rekeyed", "web@rekeyed.test", "--no-check")
	known = filepath.Join(e.dir, "known_hosts")
	oldKey, newKey = testKey(t), testKey(t)
	os.WriteFile(known, []byte(knownhosts.Line([]string{"rekeyed.test"}, oldKey)+"\n"), 0o600)
	e.keyRun = func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch name {
		case "ssh":
			return fmt.Appendf(nil, "hostname rekeyed.test\nport 22\nuserknownhostsfile %s\nhashknownhosts no\n", known), nil
		case "ssh-keyscan":
			return []byte("rekeyed.test " + string(ssh.MarshalAuthorizedKey(newKey))), nil
		}
		return nil, fmt.Errorf("unexpected %s", name)
	}
	return e, known, oldKey, newKey
}

func TestCheckExplainsHostKey(t *testing.T) {
	e, known, oldKey, newKey := keyEnv(t)
	out, _ := e.run("check", "rekeyed")
	for _, want := range []string{
		"CHANGED",
		"server offers:    ssh-ed25519 " + ssh.FingerprintSHA256(newKey),
		"known_hosts has:  ssh-ed25519 " + ssh.FingerprintSHA256(oldKey) + " (" + known + ":1)",
		"ssh looks up:     rekeyed.test",
		"haven trust rekeyed --fingerprint",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("check output lacks %q:\n%s", want, out)
		}
	}

	out, _ = e.run("check", "rekeyed", "--json")
	var res []struct {
		Name    string `json:"name"`
		HostKey *struct {
			Status string `json:"status"`
			Known  []struct {
				Line int `json:"line"`
			} `json:"known_keys"`
		} `json:"host_key"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].HostKey == nil || res[0].HostKey.Status != "changed" || len(res[0].HostKey.Known) != 1 {
		t.Errorf("check --json = %s", out)
	}

	// other failures don't get a diagnosis
	e.ok("add", "down", "web@down.test", "--no-check")
	if out, _ := e.run("check", "down", "--json"); strings.Contains(out, "host_key") {
		t.Errorf("diagnosis for a non host key failure:\n%s", out)
	}
}

func TestTrustCommand(t *testing.T) {
	e, known, oldKey, newKey := keyEnv(t)
	before, _ := os.ReadFile(known)

	out := e.ok("trust", "rekeyed")
	if !strings.Contains(out, "Nothing changed") || !strings.Contains(out, ssh.FingerprintSHA256(newKey)) {
		t.Errorf("trust without fingerprint:\n%s", out)
	}
	e.fails("nothing changed", "trust", "rekeyed", "--fingerprint", ssh.FingerprintSHA256(oldKey))
	if after, _ := os.ReadFile(known); string(after) != string(before) {
		t.Fatal("refused trust changed known_hosts")
	}

	out = e.ok("trust", "rekeyed", "--fingerprint", ssh.FingerprintSHA256(newKey))
	if !strings.Contains(out, "trusted ssh-ed25519 "+ssh.FingerprintSHA256(newKey)) {
		t.Errorf("trust output: %q", out)
	}
	if after, _ := os.ReadFile(known); strings.Contains(string(after), string(ssh.MarshalAuthorizedKey(oldKey))[12:40]) {
		t.Error("old key still in known_hosts")
	}
	if out := e.ok("trust", "rekeyed", "--fingerprint", ssh.FingerprintSHA256(newKey)); !strings.Contains(out, "already trusted") {
		t.Errorf("second trust: %q", out)
	}
	e.fails("no host matches", "trust", "nowhere")
}

func TestAcceptNew(t *testing.T) {
	e := newEnv(t)
	var seen []string
	e.execRun = func(_ context.Context, args []string, _ io.Reader, _, _ io.Writer) (int, error) {
		seen = args
		return 0, nil
	}
	e.ok("exec", "--accept-new", "acme", "true")
	if !strings.Contains(strings.Join(seen, " "), "-o StrictHostKeyChecking=accept-new web@acme.test") {
		t.Errorf("exec args = %q", seen)
	}
	e.ok("exec", "acme", "true")
	if strings.Contains(strings.Join(seen, " "), "accept-new") {
		t.Errorf("accept-new without the flag: %q", seen)
	}

	e.ok("file", "list", "--accept-new", "acme:"+e.dir)
	if len(e.dialed) != 1 || !strings.Contains(e.dialed[0].ExtraArgs, "StrictHostKeyChecking=accept-new") {
		t.Errorf("dialed = %+v", e.dialed)
	}
	e.ok("cp", "--accept-new", "--overwrite", e.write("x.txt", "x"), "acme:"+e.path("y.txt"))
	if len(e.dialed) != 2 || !strings.Contains(e.dialed[1].ExtraArgs, "accept-new") {
		t.Errorf("cp dialed = %+v", e.dialed)
	}
}
