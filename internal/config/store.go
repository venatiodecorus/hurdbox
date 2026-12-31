package config

import (
	"bytes"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"
	"github.com/venatiodecorus/hurdbox/internal/atomicfile"
)

type secretsFile struct {
	Version int               `toml:"version"`
	Secrets map[string]string `toml:"secrets"`
}

// Store owns live configuration and secrets for a daemon.
type Store struct {
	mu           sync.RWMutex
	dir          string
	config       Config
	secrets      map[string]string
	revision     uint64
	configStamp  fileStamp
	secretsStamp fileStamp
}

type fileStamp struct {
	exists  bool
	modTime int64
	size    int64
}

func NewStore(dir string) (*Store, error) {
	cfg, err := Load(dir + "/config.toml")
	if err != nil {
		return nil, err
	}
	secrets, err := loadSecrets(dir + "/secrets.toml")
	if err != nil {
		return nil, err
	}
	store := &Store{dir: dir, config: cfg, secrets: secrets, revision: 1}
	store.configStamp = stampFile(dir + "/config.toml")
	store.secretsStamp = stampFile(dir + "/secrets.toml")
	return store, nil
}

func (s *Store) Dir() string { return s.dir }

func (s *Store) Get() (Config, uint64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.config.Clone(), s.revision
}

func (s *Store) Save(cfg Config) (uint64, error) {
	data, err := Encode(cfg)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := atomicfile.Write(s.dir+"/config.toml", data, 0o600); err != nil {
		return 0, err
	}
	s.config = cfg.Normalized()
	s.configStamp = stampFile(s.dir + "/config.toml")
	s.revision++
	return s.revision, nil
}

func (s *Store) Secret(host string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	secret, ok := s.secrets[host]
	return secret, ok
}

func (s *Store) SecretHosts() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	hosts := make([]string, 0, len(s.secrets))
	for host := range s.secrets {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	return hosts
}

func (s *Store) SetSecret(host, value string) error {
	host = strings.TrimSpace(host)
	if host == "" || value == "" {
		return fmt.Errorf("host and secret must not be empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	updated := cloneSecrets(s.secrets)
	updated[host] = value
	return s.saveSecretsLocked(updated)
}

func (s *Store) DeleteSecret(host string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.secrets[host]; !ok {
		return fmt.Errorf("no secret for %s", host)
	}
	updated := cloneSecrets(s.secrets)
	delete(updated, host)
	return s.saveSecretsLocked(updated)
}

func (s *Store) saveSecretsLocked(updated map[string]string) error {
	data, err := encodeSecrets(updated)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(s.dir+"/secrets.toml", data, 0o600); err != nil {
		return err
	}
	s.secrets = updated
	s.secretsStamp = stampFile(s.dir + "/secrets.toml")
	s.revision++
	return nil
}

func loadSecrets(path string) (map[string]string, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm() != 0o600 {
		return nil, fmt.Errorf("refusing secrets file %s with mode %04o (want 0600)", path, info.Mode().Perm())
	}
	var file secretsFile
	md, err := toml.DecodeFile(path, &file)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if unknown := md.Undecoded(); len(unknown) > 0 {
		return nil, fmt.Errorf("parse %s: unknown key %s", path, unknown[0])
	}
	if file.Version != CurrentVersion {
		return nil, fmt.Errorf("secrets version must be %d", CurrentVersion)
	}
	if file.Secrets == nil {
		file.Secrets = map[string]string{}
	}
	for host, value := range file.Secrets {
		if strings.TrimSpace(host) == "" || value == "" {
			return nil, fmt.Errorf("secrets hosts and values must not be empty")
		}
	}
	return file.Secrets, nil
}

func encodeSecrets(secrets map[string]string) ([]byte, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(secretsFile{Version: CurrentVersion, Secrets: secrets}); err != nil {
		return nil, fmt.Errorf("encode secrets: %w", err)
	}
	return buf.Bytes(), nil
}

func cloneSecrets(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for host, value := range in {
		out[host] = value
	}
	return out
}

// Reload picks up direct, atomic edits to config and secrets files. Invalid
// replacements leave the last known-good snapshot active and return an error.
func (s *Store) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	configStamp := stampFile(s.dir + "/config.toml")
	secretsStamp := stampFile(s.dir + "/secrets.toml")
	if configStamp == s.configStamp && secretsStamp == s.secretsStamp {
		return nil
	}
	cfg, err := Load(s.dir + "/config.toml")
	if err != nil {
		return err
	}
	secrets, err := loadSecrets(s.dir + "/secrets.toml")
	if err != nil {
		return err
	}
	s.config = cfg
	s.secrets = secrets
	s.configStamp = configStamp
	s.secretsStamp = secretsStamp
	s.revision++
	return nil
}

func stampFile(path string) fileStamp {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	return fileStamp{exists: true, modTime: info.ModTime().UnixNano(), size: info.Size()}
}
