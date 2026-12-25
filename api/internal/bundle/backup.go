package bundle

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"golang.org/x/crypto/scrypt"
)

// BackupVersion is the format of a backup file. The key derivation below is part of it:
// the file does not say how to derive the key, so a crafted one cannot ask for a cost that
// would exhaust the server.
const BackupVersion = 1

const (
	backupAAD = "vesta-backup-v1"

	// MinPassphrase is the shortest passphrase accepted. The file is meant to be kept
	// somewhere else for a long time, where anyone who finds it can guess at leisure.
	MinPassphrase = 12

	scryptN, scryptR, scryptP = 1 << 16, 8, 1

	// maxBackupSize bounds what a file may unpack to.
	maxBackupSize = 256 << 20
)

// ErrBackupPassphrase covers a wrong passphrase and a damaged file, which look the same.
var ErrBackupPassphrase = errors.New("the passphrase is wrong, or the file is damaged")

// BackupFile is a whole Vesta installation, encrypted with a passphrase.
//
// A project bundle is sealed to the key of an instance that already exists. A backup is for
// the opposite case: the instance that will read it may not have been built yet.
type BackupFile struct {
	Version    int    `json:"vestaBackup"`
	CreatedAt  string `json:"createdAt"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

// Backup is what a BackupFile holds.
type Backup struct {
	CreatedAt    string `json:"createdAt"`
	VestaVersion string `json:"vestaVersion,omitempty"`
	// Objects are Kubernetes objects in the order they have to be created.
	Objects []json.RawMessage `json:"objects"`
	// Tables holds database rows by table name.
	Tables map[string][]map[string]interface{} `json:"tables"`
	// TOTP holds each user's authenticator secret. In the database it is encrypted with a
	// key that belongs to the installation, which a new one does not have.
	TOTP map[string]string `json:"totp,omitempty"`
}

// CheckPassphrase reports a passphrase too short to protect a backup.
func CheckPassphrase(p string) error {
	if len([]rune(p)) < MinPassphrase {
		return fmt.Errorf("use a passphrase of at least %d characters", MinPassphrase)
	}
	return nil
}

func backupKey(passphrase string, salt []byte) ([]byte, error) {
	return scrypt.Key([]byte(passphrase), salt, scryptN, scryptR, scryptP, 32)
}

// SealBackup encrypts a backup with a passphrase.
func SealBackup(passphrase string, b *Backup) (*BackupFile, error) {
	if err := CheckPassphrase(passphrase); err != nil {
		return nil, err
	}
	b.CreatedAt = time.Now().UTC().Format(time.RFC3339)

	var plain bytes.Buffer
	zw := gzip.NewWriter(&plain)
	if err := json.NewEncoder(zw).Encode(b); err != nil {
		return nil, fmt.Errorf("encoding the backup: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}

	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	key, err := backupKey(passphrase, salt)
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	encode := base64.StdEncoding.EncodeToString
	return &BackupFile{
		Version: BackupVersion, CreatedAt: b.CreatedAt, Salt: encode(salt), Nonce: encode(nonce),
		Ciphertext: encode(gcm.Seal(nil, nonce, plain.Bytes(), []byte(backupAAD))),
	}, nil
}

// OpenBackup decrypts a backup.
func OpenBackup(passphrase string, f *BackupFile) (*Backup, error) {
	if f == nil || f.Version == 0 {
		return nil, errors.New("this is not a Vesta backup file")
	}
	if f.Version != BackupVersion {
		return nil, fmt.Errorf("this backup uses format %d and this Vesta reads format %d; update Vesta first", f.Version, BackupVersion)
	}
	var parts [3][]byte
	for i, s := range []string{f.Salt, f.Nonce, f.Ciphertext} {
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, ErrBackupPassphrase
		}
		parts[i] = raw
	}
	key, err := backupKey(passphrase, parts[0])
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(parts[1]) != gcm.NonceSize() {
		return nil, ErrBackupPassphrase
	}
	plain, err := gcm.Open(nil, parts[1], parts[2], []byte(backupAAD))
	if err != nil {
		return nil, ErrBackupPassphrase
	}

	zr, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		return nil, ErrBackupPassphrase
	}
	raw, err := io.ReadAll(io.LimitReader(zr, maxBackupSize+1))
	if err != nil {
		return nil, ErrBackupPassphrase
	}
	if len(raw) > maxBackupSize {
		return nil, errors.New("the backup is too large")
	}
	var out Backup
	// Numbers stay as written: a float would turn a large id or port into 1e+06.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, ErrBackupPassphrase
	}
	return &out, nil
}
