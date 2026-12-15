package hostkey

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func newKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// fake answers ssh -G and ssh-keyscan for host h on port 2222.
type fake struct {
	knownHosts string
	server     ssh.PublicKey
	hash       bool
	calls      []string
}

func (f *fake) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	switch name {
	case "ssh":
		hash := "no"
		if f.hash {
			hash = "yes"
		}
		return fmt.Appendf(nil, "user web\nhostname h.example\nport 2222\nuserknownhostsfile %s %s.missing\nglobalknownhostsfile /nonexistent/ssh_known_hosts\nhashknownhosts %s\nstricthostkeychecking ask\nproxyjump none\n", f.knownHosts, f.knownHosts, hash), nil
	case "ssh-keyscan":
		return []byte("# h.example:2222 SSH-2.0-OpenSSH\n[h.example]:2222 " + string(ssh.MarshalAuthorizedKey(f.server))), nil
	}
	return nil, fmt.Errorf("unexpected %s", name)
}

func setup(t *testing.T, known ...ssh.PublicKey) (*fake, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "known_hosts")
	var b strings.Builder
	b.WriteString("other.example " + string(ssh.MarshalAuthorizedKey(newKey(t))))
	for _, k := range known {
		b.WriteString(knownhosts.Line([]string{"[h.example]:2222"}, k) + "\n")
	}
	if err := os.WriteFile(file, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return &fake{knownHosts: file}, file
}

func TestDiagnose(t *testing.T) {
	ctx := context.Background()
	oldKey, newK := newKey(t), newKey(t)

	f, _ := setup(t, oldKey)
	f.server = oldKey
	r := Diagnose(ctx, f.run, []string{"-p", "2222"}, "web@h.example")
	if r.Status != StatusOK || r.LookupName != "[h.example]:2222" || len(r.Known) != 1 || r.Error != "" {
		t.Errorf("ok report = %+v", r)
	}
	if f.calls[0] != "ssh -G -p 2222 web@h.example" || f.calls[1] != "ssh-keyscan -T 5 -p 2222 h.example" {
		t.Errorf("calls = %q", f.calls)
	}
	if r.Command != "ssh -p 2222 web@h.example" {
		t.Errorf("command = %q", r.Command)
	}

	f.server = newK
	r = Diagnose(ctx, f.run, nil, "h")
	if r.Status != StatusChanged || len(r.Server) != 1 || r.Server[0].Fingerprint != ssh.FingerprintSHA256(newK) {
		t.Errorf("changed report = %+v", r)
	}
	if len(r.Known) != 1 || r.Known[0].Fingerprint != ssh.FingerprintSHA256(oldKey) || r.Known[0].Line != 2 {
		t.Errorf("known = %+v", r.Known)
	}
	text := Describe("acme", r)
	for _, want := range []string{"CHANGED", ssh.FingerprintSHA256(newK), ssh.FingerprintSHA256(oldKey) + " (" + f.knownHosts + ":2)", "[h.example]:2222"} {
		if !strings.Contains(text, want) {
			t.Errorf("describe lacks %q:\n%s", want, text)
		}
	}

	f, _ = setup(t)
	f.server = newK
	if r := Diagnose(ctx, f.run, nil, "h"); r.Status != StatusUnknown || len(r.Known) != 0 {
		t.Errorf("unknown report = %+v", r)
	}
}

func TestTrust(t *testing.T) {
	ctx := context.Background()
	oldKey, newK := newKey(t), newKey(t)
	f, file := setup(t, oldKey)
	f.server = newK
	r := Diagnose(ctx, f.run, nil, "h")

	if _, _, err := Trust(r, ssh.FingerprintSHA256(oldKey)); err == nil || !strings.Contains(err.Error(), "nothing changed") {
		t.Errorf("trusting a fingerprint the server doesn't offer: %v", err)
	}
	before, _ := os.ReadFile(file)
	if _, _, err := Trust(r, "SHA256:wrong"); err == nil {
		t.Error("wrong fingerprint accepted")
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) {
		t.Fatal("a refused trust changed known_hosts")
	}

	// without the "SHA256:" prefix works too
	k, changed, err := Trust(r, strings.TrimPrefix(ssh.FingerprintSHA256(newK), "SHA256:"))
	if err != nil || !changed || k.File != file || k.Line != 2 {
		t.Fatalf("trust = %+v %v %v", k, changed, err)
	}
	if old, _ := os.ReadFile(file + ".old"); string(old) != string(before) {
		t.Error("no .old copy")
	}
	if r := Diagnose(ctx, f.run, nil, "h"); r.Status != StatusOK || len(r.Known) != 1 {
		t.Errorf("after trust = %+v", r)
	}
	if b, _ := os.ReadFile(file); !strings.HasPrefix(string(b), "other.example ") || strings.Count(string(b), "\n") != 2 {
		t.Errorf("known_hosts after trust:\n%s", b)
	}

	// trusting it again changes nothing
	r = Diagnose(ctx, f.run, nil, "h")
	if _, changed, err := Trust(r, ssh.FingerprintSHA256(newK)); err != nil || changed {
		t.Errorf("second trust: changed=%v %v", changed, err)
	}
}

func TestTrustHashedAndNewFile(t *testing.T) {
	ctx := context.Background()
	k := newKey(t)
	file := filepath.Join(t.TempDir(), "ssh", "known_hosts")
	f := &fake{knownHosts: file, server: k, hash: true}
	r := Diagnose(ctx, f.run, nil, "h")
	if r.Status != StatusUnknown {
		t.Fatalf("status = %s (%s)", r.Status, r.Error)
	}
	if _, changed, err := Trust(r, ssh.FingerprintSHA256(k)); err != nil || !changed {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(file)
	if !strings.HasPrefix(string(b), "|1|") || strings.Contains(string(b), "h.example") {
		t.Errorf("not hashed: %s", b)
	}
	if r := Diagnose(ctx, f.run, nil, "h"); r.Status != StatusOK {
		t.Errorf("hashed entry not found: %+v", r)
	}
}

func TestFailure(t *testing.T) {
	for _, msg := range []string{
		"Host key verification failed.",
		"No ED25519 host key is known for h and you have requested strict checking.",
		"@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @",
	} {
		if !Failure(msg) {
			t.Errorf("not a host key failure: %q", msg)
		}
	}
	if Failure("Permission denied (publickey).") {
		t.Error("auth failure taken for a host key failure")
	}
}
