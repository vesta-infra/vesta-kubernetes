package services

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/db"
)

type memSettings map[string]string

func (m memSettings) GetSetting(_ context.Context, k string) (string, error) {
	if v, ok := m[k]; ok {
		return v, nil
	}
	return "", db.ErrNotFound
}
func (m memSettings) SetSetting(_ context.Context, k, v, _ string) error { m[k] = v; return nil }
func (m memSettings) DeleteSetting(_ context.Context, k string) error    { delete(m, k); return nil }

func ptr(s string) *string { return &s }

func TestInstanceEmailKeepsThePasswordOutOfTheDatabase(t *testing.T) {
	ctx, store, k8s := context.Background(), memSettings{}, fake.NewSimpleClientset()
	e := NewInstanceEmail(store, k8s)
	in := EmailSettings{Host: "smtp.example.com", Username: "vesta", From: "Vesta <vesta@example.com>"}

	if cfg, err := e.config(ctx); cfg != nil || err != nil {
		t.Fatalf("unset settings gave %+v, %v", cfg, err)
	}
	saved, err := e.Save(ctx, in, ptr("hunter2"), "")
	if err != nil || saved.Port != "587" || !saved.HasPassword {
		t.Fatalf("saved %+v, %v", saved, err)
	}
	if strings.Contains(store[db.SettingInstanceEmail], "hunter2") {
		t.Fatal("the password was written to the database")
	}

	// Saving again without a password keeps it.
	in.From = "ops@example.com"
	if _, err := e.Save(ctx, in, nil, ""); err != nil {
		t.Fatal(err)
	}
	if cfg, err := e.config(ctx); err != nil || cfg.Password != "hunter2" || cfg.From != "ops@example.com" {
		t.Fatalf("after an edit: %+v, %v", cfg, err)
	}

	// The stored password must not follow the settings to a different server.
	moved := in
	moved.Host = "smtp.elsewhere.example"
	if _, err := e.Save(ctx, moved, nil, ""); !errors.Is(err, ErrInvalidEmailSettings) {
		t.Fatalf("changing server without the password: %v", err)
	}

	if err := e.Delete(ctx); err != nil {
		t.Fatal(err)
	}
	left, _ := k8s.CoreV1().Secrets(instanceEmailNamespace).List(ctx, metav1.ListOptions{})
	if len(store) != 0 || len(left.Items) != 0 {
		t.Fatalf("left behind: %v, %d secrets", store, len(left.Items))
	}
}

func TestInstanceEmailRefusesBadSettings(t *testing.T) {
	ok := EmailSettings{Host: "smtp.example.com", Port: "587", From: "a@example.com"}
	for name, change := range map[string]func(*EmailSettings){
		"no host":         func(s *EmailSettings) { s.Host = "" },
		"host as a URL":   func(s *EmailSettings) { s.Host = "https://smtp.example.com" },
		"port":            func(s *EmailSettings) { s.Port = "smtp" },
		"from":            func(s *EmailSettings) { s.From = "nobody" },
		"header smuggled": func(s *EmailSettings) { s.From = "a@example.com\r\nBcc: b@example.com" },
	} {
		in := ok
		change(&in)
		if _, err := NewInstanceEmail(memSettings{}, fake.NewSimpleClientset()).Save(context.Background(), in, nil, ""); !errors.Is(err, ErrInvalidEmailSettings) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// With no settings of its own the instance sends nothing: a project's mail server belongs to
// the project's members, who could read the code. The nil db makes reaching for one panic.
func TestSystemMailNeverUsesAProjectChannel(t *testing.T) {
	n := &Notifier{instance: NewInstanceEmail(memSettings{}, fake.NewSimpleClientset())}
	if err := n.SendPasswordResetEmail("u@example.com", "code"); err == nil || !strings.Contains(err.Error(), "no email settings") {
		t.Errorf("reset: %v", err)
	}
	if err := n.SendInviteEmail("u@example.com", "u", "admin", "https://v/x?token"); err != nil {
		t.Errorf("invite: %v", err)
	}
}

// A password that is recorded but gone must fail, not fall through to a project channel.
func TestMissingMailPasswordIsAnError(t *testing.T) {
	ctx, k8s := context.Background(), fake.NewSimpleClientset()
	e := NewInstanceEmail(memSettings{}, k8s)
	if _, err := e.Save(ctx, EmailSettings{Host: "smtp.example.com", Username: "v", From: "a@example.com"}, ptr("x"), ""); err != nil {
		t.Fatal(err)
	}
	_ = k8s.CoreV1().Secrets(instanceEmailNamespace).Delete(ctx, instanceEmailSecret, metav1.DeleteOptions{})
	n := &Notifier{instance: e} // a nil db: reaching for a project channel would panic
	if err := n.SendPasswordResetEmail("u@example.com", "code"); err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("got %v", err)
	}
}

// fakeSMTP accepts one message and returns everything the client said.
func fakeSMTP(t *testing.T) (host, port string, said <-chan string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	out := make(chan string, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var got strings.Builder
		reply := func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
		reply("220 test")
		data := false
		for r := bufio.NewScanner(conn); r.Scan(); {
			line := r.Text()
			got.WriteString(line + "\n")
			switch {
			case data && line == ".":
				data = false
				reply("250 queued")
			case data:
			case strings.HasPrefix(line, "EHLO"):
				reply("250-test\r\n250 AUTH PLAIN")
			case strings.HasPrefix(line, "AUTH"):
				reply("235 ok")
			case line == "DATA":
				data = true
				reply("354 go on")
			case line == "QUIT":
				reply("221 bye")
				out <- got.String()
				return
			default:
				reply("250 ok")
			}
		}
	}()
	host, port, _ = net.SplitHostPort(l.Addr().String())
	return host, port, out
}

func TestSystemMailUsesTheInstanceSettings(t *testing.T) {
	for name, send := range map[string]func(*Notifier) error{
		"reset": func(n *Notifier) error { return n.SendPasswordResetEmail("u@example.com", "code-123") },
		"invite": func(n *Notifier) error {
			return n.SendInviteEmail("u@example.com", "u", "admin", "https://v/x?code-123")
		},
	} {
		t.Run(name, func(t *testing.T) {
			host, port, said := fakeSMTP(t)
			e := NewInstanceEmail(memSettings{}, fake.NewSimpleClientset())
			if _, err := e.Save(context.Background(), EmailSettings{Host: host, Port: port, Username: "vesta", From: "Vesta <vesta@example.com>"}, ptr("pw"), ""); err != nil {
				t.Fatal(err)
			}
			if err := send(&Notifier{instance: e}); err != nil {
				t.Fatal(err)
			}
			got := <-said
			for _, want := range []string{"AUTH PLAIN", "MAIL FROM:<vesta@example.com>", "RCPT TO:<u@example.com>", "From: Vesta <vesta@example.com>", "code-123"} {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q in:\n%s", want, got)
				}
			}
		})
	}
}
