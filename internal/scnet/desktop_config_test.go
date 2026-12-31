package scnet

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"
)

func makeEncryptedEntry(t *testing.T, prefix string, keyParts []any, inner map[string]any) string {
	t.Helper()
	keyJSON, err := jsStringifyBytes(keyParts)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(keyJSON)
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := []byte("0123456789ab") // 固定 12 字节测试向量
	plain, err := json.Marshal(inner)
	if err != nil {
		t.Fatal(err)
	}
	sealed := gcm.Seal(nil, nonce, plain, nil)
	tag := sealed[len(sealed)-16:]
	ct := sealed[:len(sealed)-16]

	// Node 格式：nonce(12) || authTag(16) || ciphertext
	blob := make([]byte, 0, len(nonce)+len(tag)+len(ct))
	blob = append(blob, nonce...)
	blob = append(blob, tag...)
	blob = append(blob, ct...)
	return prefix + base64.StdEncoding.EncodeToString(blob)
}

func TestParseDesktopConfigV451LocalAndManaged(t *testing.T) {
	// 故意加入包含 `<>&` 与反斜杠的 Windows userData 路径和大整数 userId，校验 JSON.stringify 兼容性。
	userDataDir := `C:\Users\dev&ops\AppData\Roaming\scnet-client`
	baseURL := "https://www.scnet.cn"

	encActive := makeEncryptedEntry(t, "local:", []any{"desktop-account/local-v1", userDataDir, baseURL, "10000000001"}, map[string]any{
		"accessToken": "tok-active-451",
		"userInfo":    map[string]any{"id": "10000000001", "userName": "alice", "fullName": "Alice"},
		"autoLogin":   map[string]any{"username": "alice", "password": "pw-secret"},
	})
	encManaged := makeEncryptedEntry(t, "local-v1:", []any{"local-v1:", baseURL, "998877665544332211"}, map[string]any{
		"accessToken": "tok-managed-v1",
		"userInfo":    map[string]any{"id": 998877665544332211, "userName": "bob"},
	})

	cfgJSON := fmt.Sprintf(`{
		"desktopActiveSession": {
			"baseUrl": %q,
			"userId": "10000000001",
			"userName": "alice",
			"encrypted": %q
		},
		"desktopManagedAccounts": [
			{
				"baseUrl": %q,
				"userId": "10000000001",
				"userName": "alice-dup",
				"encrypted": %q
			},
			{
				"baseUrl": %q,
				"userId": "998877665544332211",
				"userName": "bob",
				"encrypted": %q
			}
		]
	}`, baseURL, encActive, baseURL, encActive, baseURL, encManaged)

	// includePasswords=false：未开启主密钥加密时不得提取明文密码。
	accts, err := ParseDesktopConfig([]byte(cfgJSON), userDataDir, false)
	if err != nil {
		t.Fatalf("ParseDesktopConfig failed: %v", err)
	}
	if len(accts) != 2 {
		t.Fatalf("want 2 deduplicated accounts, got %d: %+v", len(accts), accts)
	}
	if accts[0].DesktopToken != "tok-active-451" || accts[0].UserName != "alice" || accts[0].AutoPassword != "" {
		t.Fatalf("unexpected acct[0]: %+v", accts[0])
	}
	if accts[1].DesktopToken != "tok-managed-v1" || accts[1].UserID != "998877665544332211" {
		t.Fatalf("unexpected acct[1]: %+v", accts[1])
	}

	// includePasswords=true：开启主密钥加密时保留 autoLogin 密码供长期续期。
	acctsWithPw, err := ParseDesktopConfig([]byte(cfgJSON), userDataDir, true)
	if err != nil || acctsWithPw[0].AutoPassword != "pw-secret" {
		t.Fatalf("expected autoLogin password when includePasswords=true: %+v err=%v", acctsWithPw, err)
	}

	// 目录路径不匹配时应明确返回解密错误。
	if _, err := ParseDesktopConfig([]byte(`{"desktopActiveSession":{"baseUrl":"https://www.scnet.cn","userId":"10000000001","encrypted":`+fmt.Sprintf("%q", encActive)+`}}`), `/wrong/dir`, false); err == nil {
		t.Fatal("expected decryption failure on mismatched userDataDir")
	}
}
