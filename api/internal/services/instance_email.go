package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"kubernetes.getvesta.sh/api/internal/db"
)

const (
	instanceEmailSecret    = "vesta-instance-email"
	instanceEmailNamespace = "vesta-system"
)

// ErrInvalidEmailSettings marks settings the caller has to correct.
var ErrInvalidEmailSettings = errors.New("invalid email settings")

// EmailSettings is the mail server Vesta sends its own mail through: password resets and
// invites. It belongs to the instance, so neither depends on a project existing.
type EmailSettings struct {
	Host     string `json:"host"`
	Port     string `json:"port"`
	Username string `json:"username"`
	From     string `json:"from"`
	// HasPassword records that the Secret holds one, so a missing Secret is an error rather
	// than an attempt to send without signing in.
	HasPassword bool `json:"hasPassword"`
}

type settingStore interface {
	GetSetting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value, updatedBy string) error
	DeleteSetting(ctx context.Context, key string) error
}

// InstanceEmail stores EmailSettings. The password lives in a Secret and is read only when
// mail is sent: whether email is configured is asked by the public login page, which should
// not cost a call to the Kubernetes API each time.
type InstanceEmail struct {
	settings settingStore
	k8s      kubernetes.Interface
}

func NewInstanceEmail(settings settingStore, k8s kubernetes.Interface) *InstanceEmail {
	return &InstanceEmail{settings: settings, k8s: k8s}
}

// Get returns the saved settings, or nil when there are none.
func (s *InstanceEmail) Get(ctx context.Context) (*EmailSettings, error) {
	raw, err := s.settings.GetSetting(ctx, db.SettingInstanceEmail)
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out EmailSettings
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("saved email settings are unreadable: %w", err)
	}
	return &out, nil
}

// Save validates and stores the settings. A nil password keeps the one already stored; an
// empty one removes it.
func (s *InstanceEmail) Save(ctx context.Context, in EmailSettings, password *string, updatedBy string) (*EmailSettings, error) {
	in.Host, in.Port = strings.TrimSpace(in.Host), strings.TrimSpace(in.Port)
	in.Username, in.From = strings.TrimSpace(in.Username), strings.TrimSpace(in.From)
	if in.Port == "" {
		in.Port = "587"
	}
	if in.Host == "" || strings.ContainsAny(in.Host, "/: \t\r\n") {
		return nil, fmt.Errorf("%w: enter the mail server as a hostname, such as smtp.example.com", ErrInvalidEmailSettings)
	}
	if p, err := strconv.Atoi(in.Port); err != nil || p < 1 || p > 65535 {
		return nil, fmt.Errorf("%w: the port must be a number from 1 to 65535", ErrInvalidEmailSettings)
	}
	if _, err := mail.ParseAddress(in.From); err != nil || strings.ContainsAny(in.From, "\r\n") {
		return nil, fmt.Errorf("%w: enter a valid From address", ErrInvalidEmailSettings)
	}

	if password == nil {
		current, err := s.Get(ctx)
		if err != nil {
			return nil, err
		}
		if current != nil && current.HasPassword {
			// Keeping it would hand the stored password to whatever server was just typed.
			if !strings.EqualFold(current.Host, in.Host) {
				return nil, fmt.Errorf("%w: enter the password again when changing the mail server", ErrInvalidEmailSettings)
			}
			// Without a username there is no login, so there is no password to keep.
			in.HasPassword = in.Username != ""
		}
	} else {
		in.HasPassword = *password != ""
		if in.HasPassword && in.Username == "" {
			return nil, fmt.Errorf("%w: a password needs a username", ErrInvalidEmailSettings)
		}
		if in.HasPassword {
			if err := s.storePassword(ctx, *password); err != nil {
				return nil, fmt.Errorf("could not store the password: %w", err)
			}
		}
	}

	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	if err := s.settings.SetSetting(ctx, db.SettingInstanceEmail, string(raw), updatedBy); err != nil {
		return nil, err
	}
	if !in.HasPassword {
		if err := s.deletePassword(ctx); err != nil {
			return nil, fmt.Errorf("settings saved, but the old password was not removed: %w", err)
		}
	}
	return &in, nil
}

// Delete removes the settings and the password.
func (s *InstanceEmail) Delete(ctx context.Context) error {
	if err := s.settings.DeleteSetting(ctx, db.SettingInstanceEmail); err != nil {
		return err
	}
	return s.deletePassword(ctx)
}

// config returns what is needed to send, or nil when nothing is saved.
func (s *InstanceEmail) config(ctx context.Context) (*emailConfig, error) {
	saved, err := s.Get(ctx)
	if err != nil || saved == nil {
		return nil, err
	}
	cfg := &emailConfig{SMTPHost: saved.Host, SMTPPort: saved.Port, Username: saved.Username, From: saved.From}
	if saved.HasPassword {
		secret, err := s.k8s.CoreV1().Secrets(instanceEmailNamespace).Get(ctx, instanceEmailSecret, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("could not read the mail password: %w", err)
		}
		cfg.Password = string(secret.Data["password"])
	}
	return cfg, nil
}

func (s *InstanceEmail) storePassword(ctx context.Context, password string) error {
	secrets := s.k8s.CoreV1().Secrets(instanceEmailNamespace)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: instanceEmailSecret, Namespace: instanceEmailNamespace,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "vesta"},
		},
		Data: map[string][]byte{"password": []byte(password)},
	}
	_, err := secrets.Create(ctx, secret, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
	}
	return err
}

func (s *InstanceEmail) deletePassword(ctx context.Context) error {
	err := s.k8s.CoreV1().Secrets(instanceEmailNamespace).Delete(ctx, instanceEmailSecret, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
