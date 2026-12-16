package crypto

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretBox(t *testing.T) {
	dir := t.TempDir()
	box := SecretBox{DataDir: dir}
	ciphertext, err := box.Encrypt("sensitive value")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "secret.key"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("key permissions: %v %v", info, err)
	}
	plain, err := box.Decrypt(ciphertext)
	if err != nil || plain != "sensitive value" {
		t.Fatalf("round trip: %q %v", plain, err)
	}
	wrong := SecretBox{Key: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 32)))}
	if _, decryptErr := wrong.Decrypt(ciphertext); decryptErr == nil {
		t.Fatal("wrong key accepted")
	}
	for _, invalid := range []string{"v2:abc", "v1:!", "v1:AA=="} {
		if _, decryptErr := box.Decrypt(invalid); decryptErr == nil {
			t.Fatalf("accepted corrupted ciphertext %q", invalid)
		}
	}
	encoded, err := wrong.Encrypt("override")
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := wrong.Decrypt(encoded); err != nil || plain != "override" {
		t.Fatalf("override: %q %v", plain, err)
	}
}
