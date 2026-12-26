package bundle

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestBackupRoundTrip(t *testing.T) {
	const pass = "correct horse battery"
	f, err := SealBackup(pass, &Backup{
		Objects: []json.RawMessage{json.RawMessage(`{"kind":"VestaApp","spec":{"port":12345678901}}`)},
		Tables:  map[string][]map[string]interface{}{"users": {{"username": "ada"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	onDisk, _ := json.Marshal(f)
	if strings.Contains(string(onDisk), "ada") {
		t.Error("contents are readable")
	}
	var back BackupFile
	if err := json.Unmarshal(onDisk, &back); err != nil {
		t.Fatal(err)
	}
	got, err := OpenBackup(pass, &back)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got.Objects[0]), "12345678901") || got.Tables["users"][0]["username"] != "ada" || got.CreatedAt == "" {
		t.Errorf("%+v", got)
	}

	if _, err := OpenBackup("correct horse batterz", &back); !errors.Is(err, ErrBackupPassphrase) {
		t.Errorf("wrong passphrase: %v", err)
	}
	raw, _ := base64.StdEncoding.DecodeString(back.Ciphertext)
	raw[len(raw)/2] ^= 1
	damaged := back
	damaged.Ciphertext = base64.StdEncoding.EncodeToString(raw)
	if _, err := OpenBackup(pass, &damaged); !errors.Is(err, ErrBackupPassphrase) {
		t.Errorf("damaged: %v", err)
	}
	newer := back
	newer.Version = 2
	if _, err := OpenBackup(pass, &newer); err == nil || !strings.Contains(err.Error(), "update Vesta") {
		t.Errorf("newer: %v", err)
	}
	for _, f := range []*BackupFile{nil, {}, {Version: 1}} {
		if _, err := OpenBackup(pass, f); err == nil {
			t.Errorf("accepted %+v", f)
		}
	}
	if _, err := SealBackup("short", &Backup{}); err == nil {
		t.Error("accepted a short passphrase")
	}
}
