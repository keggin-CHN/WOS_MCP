package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	ConfigPath    string
	KeyPath       string
	keyMu         sync.Mutex
	keyCache      []byte
	keyCacheID    string
	downloadDirMu sync.RWMutex
	downloadDir   string
	configMu      sync.Mutex
)

// isUNCOrDevicePath detects Windows UNC network shares (\\server\share, //server/share,
// and mixed-slash variants like \/server\share or /\server\share) and Win32 device
// namespaces (\\.\..., \\?\...) before filepath.Clean can normalize them into UNC paths.
func isUNCOrDevicePath(p string) bool {
	if len(p) < 2 {
		return false
	}
	first := p[0] == '\\' || p[0] == '/'
	second := p[1] == '\\' || p[1] == '/'
	return first && second
}

func validateDownloadDirPath(dp string) (string, error) {
	dp = strings.TrimSpace(dp)
	if dp == "" {
		return "", errors.New("download_path cannot be empty")
	}
	lower := strings.ToLower(dp)
	if isUNCOrDevicePath(dp) ||
		strings.Contains(lower, "://") || strings.HasPrefix(lower, "file:") {
		return "", errors.New("download_path must be a local filesystem directory (UNC/URL paths are not allowed)")
	}
	if !filepath.IsAbs(dp) {
		dp = filepath.Join(filepath.Dir(ConfigPath), dp)
	}
	return filepath.Clean(dp), nil
}

func getDownloadDir() string {
	downloadDirMu.RLock()
	d := downloadDir
	downloadDirMu.RUnlock()
	return d
}

func setDownloadDir(dp string) {
	downloadDirMu.Lock()
	downloadDir = dp
	downloadDirMu.Unlock()
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if dir != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	var renameErr error
	for attempt := 0; attempt < 4; attempt++ {
		renameErr = os.Rename(tmpName, path)
		if renameErr == nil {
			break
		}
		time.Sleep(time.Duration(attempt+1) * 20 * time.Millisecond)
	}
	if renameErr != nil {
		return renameErr
	}
	cleanup = false
	return nil
}

func initPaths() {
	execPath, err := os.Executable()
	if err == nil {
		baseDir := filepath.Dir(execPath)
		ConfigPath = filepath.Join(baseDir, "config.json")
		KeyPath = filepath.Join(baseDir, "config.key")

		cwd, _ := os.Getwd()
		if _, err := os.Stat(filepath.Join(cwd, "config.json")); err == nil {
			ConfigPath = filepath.Join(cwd, "config.json")
			KeyPath = filepath.Join(cwd, "config.key")
		}
	} else {
		cwd, _ := os.Getwd()
		ConfigPath = filepath.Join(cwd, "config.json")
		KeyPath = filepath.Join(cwd, "config.key")
	}

	cfg := LoadConfig()
	dpStr, ok := cfg["download_path"].(string)
	if !ok || dpStr == "" {
		dpStr = "download"
	}
	validated, err := validateDownloadDirPath(dpStr)
	if err != nil {
		log.Printf("[config] Ignoring unsafe download_path %q: %v; falling back to default download directory\n", dpStr, err)
		validated = filepath.Join(filepath.Dir(ConfigPath), "download")
	}
	setDownloadDir(validated)
	os.MkdirAll(validated, 0755)
}

func init() {
	initPaths()
}

// Config represents the config.json file
type Config map[string]interface{}

func loadConfigLocked() Config {
	if _, err := os.Stat(ConfigPath); err != nil {
		return make(Config)
	}
	data, err := os.ReadFile(ConfigPath)
	if err != nil {
		log.Printf("Error reading config: %v\n", err)
		return make(Config)
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		log.Printf("Error unmarshaling config: %v\n", err)
		return make(Config)
	}
	if cfg == nil {
		return make(Config)
	}
	return cfg
}

// LoadConfig loads the configuration from ConfigPath.
func LoadConfig() Config {
	configMu.Lock()
	defer configMu.Unlock()
	return loadConfigLocked()
}

func getStr(cfg Config, key string) string {
	if val, ok := cfg[key].(string); ok {
		return val
	}
	return ""
}

func getInt(cfg Config, key string, defaultVal int) int {
	if val, ok := cfg[key].(float64); ok {
		return int(val)
	}
	if val, ok := cfg[key].(int); ok {
		return val
	}
	return defaultVal
}

func getMap(cfg Config, key string) map[string]interface{} {
	if val, ok := cfg[key].(map[string]interface{}); ok {
		return val
	}
	return make(map[string]interface{})
}

func getStringSlice(cfg Config, key string) []string {
	var values []string
	switch raw := cfg[key].(type) {
	case []string:
		values = raw
	case []interface{}:
		for _, value := range raw {
			if s, ok := value.(string); ok && s != "" {
				values = append(values, s)
			}
		}
	}
	return values
}

func saveConfigLocked(cfg Config) error {
	saved := make(Config, len(cfg))
	for key, value := range cfg {
		saved[key] = value
	}

	// Migrate any plaintext password into AES-256-GCM password_enc.
	plainPwd := ""
	for _, field := range []string{"password", "wos_password", "cnki_password"} {
		if v := getStr(saved, field); v != "" && plainPwd == "" {
			plainPwd = v
		}
		delete(saved, field)
	}
	if plainPwd != "" {
		enc, err := EncryptSecret(plainPwd)
		if err != nil {
			return err
		}
		saved["password_enc"] = enc
		delete(saved, "wos_password_enc")
		delete(saved, "cnki_password_enc")
	}

	if getStr(saved, "download_path") == "" {
		saved["download_path"] = "download"
	}
	if getInt(saved, "port", 0) == 0 {
		saved["port"] = 5000
	}

	data, err := json.MarshalIndent(saved, "", "    ")
	if err != nil {
		return err
	}
	return writeFileAtomic(ConfigPath, data, 0600)
}

// SaveConfig saves the configuration to ConfigPath atomically with 0600 permissions,
// migrating any plaintext password fields into AES-256-GCM password_enc.
func SaveConfig(cfg Config) error {
	configMu.Lock()
	defer configMu.Unlock()
	return saveConfigLocked(cfg)
}

var errNoConfigWrite = errors.New("no config write needed")

// UpdateConfig runs an atomic read-modify-write transaction on config.json while
// holding configMu, preventing concurrent session refreshes and settings saves from
// clobbering each other's fields (e.g. sso_cookies, wos_sid, port).
func UpdateConfig(fn func(cfg Config) error) error {
	configMu.Lock()
	defer configMu.Unlock()
	cfg := loadConfigLocked()
	if err := fn(cfg); err != nil {
		return err
	}
	return saveConfigLocked(cfg)
}

func getKey() ([]byte, error) {
	envKey := os.Getenv("WOS_CONFIG_KEY")
	cacheID := envKey + "|" + KeyPath

	keyMu.Lock()
	defer keyMu.Unlock()
	if keyCache != nil && keyCacheID == cacheID {
		return keyCache, nil
	}

	if envKey != "" {
		hash := sha256.Sum256([]byte(envKey))
		keyCache = hash[:]
		keyCacheID = cacheID
		return keyCache, nil
	}

	if KeyPath != "" {
		data, err := os.ReadFile(KeyPath)
		if err == nil {
			if len(data) != 32 {
				return nil, fmt.Errorf("invalid config.key length %d (expected 32); refusing to overwrite existing key file", len(data))
			}
			keyCache = data
			keyCacheID = cacheID
			return keyCache, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("cannot read existing config.key (%v); refusing to overwrite", err)
		}
	}

	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("failed to generate random key: %w", err)
	}
	if KeyPath != "" {
		if err := writeFileAtomic(KeyPath, key, 0600); err != nil {
			return nil, fmt.Errorf("failed to persist new config.key: %w", err)
		}
		log.Printf("[config_util] Generated config key file: %s (Do not share/delete)\n", KeyPath)
	}
	keyCache = key
	keyCacheID = cacheID
	return keyCache, nil
}

// EncryptSecret encrypts a plaintext string using AES-256-GCM.
func EncryptSecret(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	key, err := getKey()
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, 12)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	aesgcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ciphertext := aesgcm.Seal(nil, nonce, []byte(plain), nil)

	finalData := append(nonce, ciphertext...)
	return base64.StdEncoding.EncodeToString(finalData), nil
}

// DecryptSecret decrypts a token string encrypted by EncryptSecret.
func DecryptSecret(token string) (string, error) {
	if token == "" {
		return "", nil
	}
	key, err := getKey()
	if err != nil {
		return "", err
	}
	data, err := base64.StdEncoding.DecodeString(token)
	if err != nil {
		return "", err
	}
	if len(data) < 28 {
		return "", errors.New("invalid encrypted data length")
	}
	nonce, ciphertext := data[:12], data[12:]
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	aesgcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	plaintext, err := aesgcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}

// GetCredentials retrieves username and password from env or config.
func GetCredentials(cfg Config) (string, string) {
	username := os.Getenv("WOS_USERNAME")
	if username == "" {
		if u, ok := cfg["username"].(string); ok {
			username = u
		}
	}

	password := os.Getenv("WOS_PASSWORD")
	if password == "" {
		for _, encField := range []string{"password_enc", "wos_password_enc", "cnki_password_enc"} {
			if val, ok := cfg[encField].(string); ok && val != "" {
				dec, err := DecryptSecret(val)
				if err == nil && dec != "" {
					password = dec
					break
				} else if err != nil {
					log.Printf("[config_util] Failed to decrypt %s (check config.key): %v\n", encField, err)
				}
			}
		}
		if password == "" {
			for _, field := range []string{"password", "wos_password", "cnki_password"} {
				if val, ok := cfg[field].(string); ok && val != "" {
					password = val
					break
				}
			}
		}
	}
	return username, password
}

// SetCredentials stores username and AES-256-GCM encrypted password in config.
func SetCredentials(cfg Config, username, password string) {
	cfg["username"] = username
	for _, field := range []string{"password", "wos_password", "cnki_password", "password_enc", "wos_password_enc", "cnki_password_enc"} {
		delete(cfg, field)
	}
	if password != "" {
		if enc, err := EncryptSecret(password); err == nil && enc != "" {
			cfg["password_enc"] = enc
		} else {
			// Fallback to SaveConfig migration if encryption unexpectedly fails.
			cfg["password"] = password
		}
	}
}
