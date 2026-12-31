package scnet

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// DesktopAccount 是从桌面客户端 config.json 解析出的单个登录账号。
type DesktopAccount struct {
	BaseURL      string
	UserID       string
	UserName     string
	FullName     string
	DesktopToken string
	AutoUsername string
	AutoPassword string
}

// desktopConfigRaw 兼容 SCNet 4.1.0（顶层明文 accessToken）与
// SCNet 4.5.1（desktopActiveSession / desktopManagedAccounts 本地 AES-256-GCM 密文）。
type desktopConfigRaw struct {
	AccessToken string `json:"accessToken"`
	UserInfo    struct {
		ID       json.RawMessage `json:"id"`
		UserName string          `json:"userName"`
		FullName string          `json:"fullName"`
	} `json:"userInfo"`
	DesktopActiveSession   *desktopEncryptedEntry  `json:"desktopActiveSession"`
	DesktopManagedAccounts []desktopEncryptedEntry `json:"desktopManagedAccounts"`
}

type desktopEncryptedEntry struct {
	BaseURL    string          `json:"baseUrl"`
	UserID     json.RawMessage `json:"userId"`
	UserName   string          `json:"userName"`
	LastUsedAt int64           `json:"lastUsedAt"`
	Encrypted  string          `json:"encrypted"`
}

type desktopDecryptedPayload struct {
	AccessToken string `json:"accessToken"`
	UserInfo    struct {
		ID       json.RawMessage `json:"id"`
		UserName string          `json:"userName"`
		FullName string          `json:"fullName"`
	} `json:"userInfo"`
	AutoLogin *struct {
		Username string `json:"username"`
		Password string `json:"password"`
	} `json:"autoLogin"`
}

// ReadDesktopAccounts 从桌面端目录（或 config.json 文件路径）读取全部可用账号。
//
// includePasswords 为 false 时不提取 autoLogin.password（避免在网关未配置
// SCNET2API_MASTER_KEY 时将桌面端密文保护的密码转为明文落盘）。
func ReadDesktopAccounts(dirOrFile string, includePasswords bool) ([]DesktopAccount, error) {
	dirOrFile = strings.TrimSpace(dirOrFile)
	if dirOrFile == "" {
		return nil, errors.New("未指定 scnet-client 数据目录")
	}
	cfgPath := dirOrFile
	userDataDir := dirOrFile
	if info, err := os.Stat(dirOrFile); err == nil {
		if info.IsDir() {
			cfgPath = filepath.Join(dirOrFile, "config.json")
			userDataDir = dirOrFile
		} else {
			userDataDir = filepath.Dir(dirOrFile)
		}
	} else {
		return nil, err
	}
	f, err := os.Open(cfgPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 32<<20))
	if err != nil {
		return nil, err
	}
	return ParseDesktopConfig(raw, userDataDir, includePasswords)
}

// ParseDesktopConfig 解析 config.json 原始字节。
//
// userDataDir 必须与 Electron `app.getPath("userData")` 一致（例如
// Windows 上的 `C:\Users\<user>\AppData\Roaming\scnet-client`），用于派生
// 4.5.1 `local:` 密文的 SHA-256 密钥。
func ParseDesktopConfig(raw []byte, userDataDir string, includePasswords bool) ([]DesktopAccount, error) {
	var cfg desktopConfigRaw
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("config.json 解析失败: %w", err)
	}

	var out []DesktopAccount
	seen := map[string]bool{}
	add := func(acct DesktopAccount) {
		acct.DesktopToken = strings.TrimSpace(acct.DesktopToken)
		acct.AutoUsername = strings.TrimSpace(acct.AutoUsername)
		if !includePasswords && acct.DesktopToken != "" {
			acct.AutoPassword = ""
		}
		if acct.DesktopToken == "" && (acct.AutoUsername == "" || acct.AutoPassword == "") {
			return
		}
		dedupKey := acct.UserID
		if dedupKey == "" {
			dedupKey = firstNonEmpty(acct.DesktopToken, acct.AutoUsername)
		}
		if seen[dedupKey] {
			return
		}
		seen[dedupKey] = true
		out = append(out, acct)
	}

	// 1. SCNet 4.5.1+: desktopActiveSession 优先，再遍历 desktopManagedAccounts。
	var entries []desktopEncryptedEntry
	if cfg.DesktopActiveSession != nil {
		entries = append(entries, *cfg.DesktopActiveSession)
	}
	entries = append(entries, cfg.DesktopManagedAccounts...)

	var decryptErr error
	for _, entry := range entries {
		if strings.TrimSpace(entry.Encrypted) == "" {
			continue
		}
		dec, err := decryptDesktopEntry(entry, userDataDir)
		if err != nil {
			decryptErr = err
			continue
		}
		uid := rawJSONIDString(entry.UserID)
		if uid == "" {
			uid = rawJSONIDString(dec.UserInfo.ID)
		}
		acct := DesktopAccount{
			BaseURL:      strings.TrimSpace(entry.BaseURL),
			UserID:       uid,
			UserName:     firstNonEmpty(dec.UserInfo.UserName, entry.UserName),
			FullName:     dec.UserInfo.FullName,
			DesktopToken: dec.AccessToken,
		}
		if dec.AutoLogin != nil {
			acct.AutoUsername = dec.AutoLogin.Username
			acct.AutoPassword = dec.AutoLogin.Password
		}
		add(acct)
	}

	// 2. 兼容 SCNet 4.1.0 顶层明文 accessToken。
	if tok := strings.TrimSpace(cfg.AccessToken); tok != "" {
		add(DesktopAccount{
			UserID:       rawJSONIDString(cfg.UserInfo.ID),
			UserName:     strings.TrimSpace(cfg.UserInfo.UserName),
			FullName:     strings.TrimSpace(cfg.UserInfo.FullName),
			DesktopToken: tok,
		})
	}

	if len(out) == 0 {
		if decryptErr != nil {
			return nil, fmt.Errorf("config.json 登录态解密失败（请确认目录路径与桌面端 userData 一致）: %w", decryptErr)
		}
		return nil, errors.New("config.json 中没有可用的已登录会话（请先在桌面端登录）")
	}
	return out, nil
}

// decryptDesktopEntry 解密 4.5.1 `local:` 或过渡版 `local-v1:` 记录。
//
// 对齐 app.asar:
//   - `local:`    key = SHA256(JSON.stringify(["desktop-account/local-v1", userDataDir, baseUrl, userId]))
//   - `local-v1:` key = SHA256(JSON.stringify(["local-v1:", baseUrl, userId]))
//   - payload = base64(nonce[12] || authTag[16] || ciphertext)
func decryptDesktopEntry(entry desktopEncryptedEntry, userDataDir string) (*desktopDecryptedPayload, error) {
	enc := strings.TrimSpace(entry.Encrypted)
	var (
		b64Part string
		key     [32]byte
		err     error
	)
	userIDVal, err := rawJSONValue(entry.UserID)
	if err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(enc, "local:"):
		b64Part = enc[len("local:"):]
		keyBytes, kerr := jsStringifyBytes([]any{"desktop-account/local-v1", userDataDir, entry.BaseURL, userIDVal})
		if kerr != nil {
			return nil, kerr
		}
		key = sha256.Sum256(keyBytes)
	case strings.HasPrefix(enc, "local-v1:"):
		b64Part = enc[len("local-v1:"):]
		keyBytes, kerr := jsStringifyBytes([]any{"local-v1:", entry.BaseURL, userIDVal})
		if kerr != nil {
			return nil, kerr
		}
		key = sha256.Sum256(keyBytes)
	default:
		return nil, errors.New("不支持的加密前缀")
	}

	blob, err := base64.StdEncoding.DecodeString(b64Part)
	if err != nil {
		return nil, fmt.Errorf("base64 解码失败: %w", err)
	}
	if len(blob) < 12+16 {
		return nil, errors.New("密文长度不足")
	}
	nonce := blob[:12]
	tag := blob[12:28]
	ciphertext := blob[28:]

	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// Go cipher.AEAD 期望密文末尾紧跟 16 字节 tag，而 Node WebCrypto/crypto 存的是 nonce || tag || ct。
	combined := make([]byte, 0, len(ciphertext)+len(tag))
	combined = append(combined, ciphertext...)
	combined = append(combined, tag...)

	plain, err := gcm.Open(nil, nonce, combined, nil)
	if err != nil {
		return nil, fmt.Errorf("AES-256-GCM 校验失败: %w", err)
	}
	var payload desktopDecryptedPayload
	if err := json.Unmarshal(plain, &payload); err != nil {
		return nil, fmt.Errorf("会话载荷解析失败: %w", err)
	}
	return &payload, nil
}

// jsStringifyBytes 生成与 Node JSON.stringify 等价的紧凑 UTF-8 JSON（不转义 `<>&`，无末尾换行）。
func jsStringifyBytes(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\r\n"), nil
}

// rawJSONValue 保留原始 JSON 标量类型（string 或 json.Number），避免大整数经 float64 丢精度。
func rawJSONValue(raw json.RawMessage) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func rawJSONIDString(raw json.RawMessage) string {
	v, err := rawJSONValue(raw)
	if err != nil || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case json.Number:
		return t.String()
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", t))
	}
}
