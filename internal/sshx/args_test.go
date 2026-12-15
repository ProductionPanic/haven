package sshx

import (
	"reflect"
	"strings"
	"testing"

	"github.com/ProductionPanic/haven/v2/internal/store"
)

func TestConnectArgs(t *testing.T) {
	cases := []struct {
		h    store.Host
		want []string
	}{
		{store.Host{User: "web", Hostname: "srv", Port: 22}, []string{"web@srv"}},
		{store.Host{Hostname: "alias"}, []string{"alias"}},
		{
			store.Host{User: "u", Hostname: "h", Port: 2222, IdentityFile: "~/.ssh/k", JumpHost: "bastion", ExtraArgs: `-o "ServerAliveInterval 30" -A`},
			[]string{"-p", "2222", "-i", "~/.ssh/k", "-J", "bastion", "-o", "ServerAliveInterval 30", "-A", "u@h"},
		},
		{
			store.Host{User: "u", Hostname: "h", RemotePath: "/var/www/my site"},
			[]string{"-t", "u@h", `cd '/var/www/my site' && exec "$SHELL" -l`},
		},
		{
			store.Host{User: "u", Hostname: "h", RemotePath: "~/public_html"},
			[]string{"-t", "u@h", `cd ~/public_html && exec "$SHELL" -l`},
		},
	}
	for _, c := range cases {
		got, err := ConnectArgs(c.h)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("ConnectArgs(%+v)\n got %q\nwant %q", c.h, got, c.want)
		}
	}
}

func TestSplitArgs(t *testing.T) {
	got, err := SplitArgs(`a  'b c' "d \"e\"" f\ g ''`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a", "b c", `d "e"`, "f g", ""}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q want %q", got, want)
	}
	if _, err := SplitArgs(`'open`); err == nil {
		t.Error("expected error for unterminated quote")
	}
}

func TestQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/var/www": "/var/www",
		"it's":     `'it'\''s'`,
		"~":        "~",
		"~/a b":    "~/'a b'",
		"$HOME/x":  "'$HOME/x'",
	} {
		if got := Quote(in); got != want {
			t.Errorf("Quote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSFTPArgs(t *testing.T) {
	got, err := SFTPArgs(store.Host{User: "u", Hostname: "h", Port: 2222, JumpHost: "j", RemotePath: "/x"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-o", "BatchMode=yes", "-o", "ServerAliveInterval=15", "-p", "2222", "-J", "j", "-s", "u@h", "sftp"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestRunArgs(t *testing.T) {
	h := store.Host{User: "u", Hostname: "h", Port: 2222}
	args, err := RunArgs(h, "~/site dir", "php artisan about")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-p", "2222", "u@h"}
	if got := args[:len(want)]; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("args = %q", args)
	}
	remote := args[len(args)-1]
	if !strings.HasPrefix(remote, "bash -lc '") {
		t.Errorf("remote = %q", remote)
	}
	script := RunScript("~/site dir", "php artisan about")
	if !strings.Contains(script, "cd ~/'site dir' || exit 1\nphp artisan about") || !strings.Contains(script, "nvm.sh") {
		t.Errorf("script = %q", script)
	}
	if strings.Contains(RunScript("", "ls"), "cd ") {
		t.Error("empty dir still changes directory")
	}
}
