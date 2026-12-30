// Package mitmcert implements pure-Go Root CA generation and dynamic SNI leaf
// certificate minting for the MITM TLS listener.
package mitmcert

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	RootCACommonName = "kokekokkor MITM Root CA"
	rootKeyFileName  = "rootCA.key"
	rootCertFileName = "rootCA.crt"
	renewalWindow    = 30 * 24 * time.Hour
	maxLeafCacheSize = 256
)

type hostMintLock struct {
	mu   sync.Mutex
	refs int
}

// Manager owns the MITM Root CA on disk and caches dynamically signed leaf
// certificates in memory for TLS SNI handshakes.
type Manager struct {
	dir string

	mu     sync.RWMutex
	caCert *x509.Certificate
	caKey  *rsa.PrivateKey
	caPEM  []byte
	leaves map[string]*tls.Certificate

	mintMu   sync.Mutex
	mintLock map[string]*hostMintLock
}

// NewManager creates a certificate manager storing CA files under dir.
func NewManager(dir string) *Manager {
	return &Manager{
		dir:      dir,
		leaves:   make(map[string]*tls.Certificate),
		mintLock: make(map[string]*hostMintLock),
	}
}

// CertPath returns the filesystem path of the Root CA certificate.
func (m *Manager) CertPath() string {
	return filepath.Join(m.dir, rootCertFileName)
}

// KeyPath returns the filesystem path of the Root CA private key.
func (m *Manager) KeyPath() string {
	return filepath.Join(m.dir, rootKeyFileName)
}

// CertExists reports whether both Root CA key and certificate exist on disk.
func (m *Manager) CertExists() bool {
	if _, err := os.Stat(m.KeyPath()); err != nil {
		return false
	}
	if _, err := os.Stat(m.CertPath()); err != nil {
		return false
	}
	return true
}

// IsExpired reports whether the Root CA is missing, unreadable, or expiring
// within the 30-day renewal window.
func (m *Manager) IsExpired() bool {
	raw, err := os.ReadFile(m.CertPath())
	if err != nil {
		return true
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return true
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return true
	}
	return cert.NotAfter.Before(time.Now().Add(renewalWindow))
}

// SHA1Fingerprint returns the uppercase hex SHA-1 fingerprint of the Root CA.
func (m *Manager) SHA1Fingerprint() (string, error) {
	raw, err := os.ReadFile(m.CertPath())
	if err != nil {
		return "", err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return "", errors.New("invalid PEM in Root CA certificate")
	}
	sum := sha1.Sum(block.Bytes)
	return strings.ToUpper(hex.EncodeToString(sum[:])), nil
}

// EnsureRootCA loads an existing valid Root CA or generates a new 10-year
// RSA-2048 Root CA if missing or expiring soon.
func (m *Manager) EnsureRootCA() (regenerated bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.CertExists() && !m.IsExpired() {
		if err := m.loadLocked(); err == nil {
			return false, nil
		}
	}

	if err := os.MkdirAll(m.dir, 0o755); err != nil {
		return false, fmt.Errorf("create mitm cert dir: %w", err)
	}

	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return false, fmt.Errorf("generate root CA key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return false, err
	}
	now := time.Now().Add(-1 * time.Hour)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   RootCACommonName,
			Organization: []string{"kokekokkor"},
			Country:      []string{"US"},
		},
		NotBefore:             now,
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return false, fmt.Errorf("sign root CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return false, fmt.Errorf("parse generated root CA: %w", err)
	}

	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(priv),
	})
	certPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: der,
	})

	if err := os.WriteFile(m.KeyPath(), keyPEM, 0o600); err != nil {
		return false, fmt.Errorf("write root CA key: %w", err)
	}
	if err := os.WriteFile(m.CertPath(), certPEM, 0o644); err != nil {
		return false, fmt.Errorf("write root CA cert: %w", err)
	}

	m.caCert = cert
	m.caKey = priv
	m.caPEM = certPEM
	m.leaves = make(map[string]*tls.Certificate)
	return true, nil
}

func (m *Manager) loadLocked() error {
	keyRaw, err := os.ReadFile(m.KeyPath())
	if err != nil {
		return err
	}
	certRaw, err := os.ReadFile(m.CertPath())
	if err != nil {
		return err
	}
	keyBlock, _ := pem.Decode(keyRaw)
	if keyBlock == nil {
		return errors.New("decode root CA key PEM")
	}
	priv, err := x509.ParsePKCS1PrivateKey(keyBlock.Bytes)
	if err != nil {
		return fmt.Errorf("parse root CA key: %w", err)
	}
	certBlock, _ := pem.Decode(certRaw)
	if certBlock == nil {
		return errors.New("decode root CA cert PEM")
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return fmt.Errorf("parse root CA cert: %w", err)
	}
	m.caCert = cert
	m.caKey = priv
	m.caPEM = certRaw
	return nil
}

// GetCertificate implements crypto/tls.Config.GetCertificate for SNI handshakes.
func (m *Manager) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	serverName := "localhost"
	if hello != nil && strings.TrimSpace(hello.ServerName) != "" {
		serverName = strings.ToLower(strings.TrimSpace(hello.ServerName))
	}

	now := time.Now()
	m.mu.RLock()
	if cached, ok := m.leaves[serverName]; ok && (cached.Leaf == nil || now.Add(renewalWindow).Before(cached.Leaf.NotAfter)) {
		m.mu.RUnlock()
		return cached, nil
	}
	m.mu.RUnlock()

	hostLock := m.acquireHostLock(serverName)
	hostLock.mu.Lock()
	defer func() {
		hostLock.mu.Unlock()
		m.releaseHostLock(serverName, hostLock)
	}()

	now = time.Now()
	m.mu.RLock()
	if cached, ok := m.leaves[serverName]; ok && (cached.Leaf == nil || now.Add(renewalWindow).Before(cached.Leaf.NotAfter)) {
		m.mu.RUnlock()
		return cached, nil
	}
	caCert, caKey := m.caCert, m.caKey
	m.mu.RUnlock()

	if caCert == nil || caKey == nil {
		m.mu.Lock()
		if m.caCert == nil || m.caKey == nil {
			if err := m.loadLocked(); err != nil {
				m.mu.Unlock()
				return nil, fmt.Errorf("root CA not loaded: %w", err)
			}
		}
		caCert, caKey = m.caCert, m.caKey
		m.mu.Unlock()
	}

	// Mint outside m.mu so concurrent handshakes for cached hosts never block
	// on RSA key generation.
	leaf, err := mintLeaf(serverName, caCert, caKey)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if len(m.leaves) >= maxLeafCacheSize {
		for k, v := range m.leaves {
			if v.Leaf != nil && !now.Add(renewalWindow).Before(v.Leaf.NotAfter) {
				delete(m.leaves, k)
			}
		}
		if len(m.leaves) >= maxLeafCacheSize {
			for k := range m.leaves {
				delete(m.leaves, k)
				break
			}
		}
	}
	m.leaves[serverName] = leaf
	m.mu.Unlock()
	return leaf, nil
}

func (m *Manager) acquireHostLock(host string) *hostMintLock {
	m.mintMu.Lock()
	defer m.mintMu.Unlock()
	if m.mintLock == nil {
		m.mintLock = make(map[string]*hostMintLock)
	}
	entry, ok := m.mintLock[host]
	if !ok {
		entry = &hostMintLock{}
		m.mintLock[host] = entry
	}
	entry.refs++
	return entry
}

func (m *Manager) releaseHostLock(host string, entry *hostMintLock) {
	m.mintMu.Lock()
	entry.refs--
	if entry.refs == 0 && m.mintLock[host] == entry {
		delete(m.mintLock, host)
	}
	m.mintMu.Unlock()
}

// TLSConfig returns a server TLS configuration backed by GetCertificate.
func (m *Manager) TLSConfig() *tls.Config {
	return &tls.Config{
		GetCertificate: m.GetCertificate,
		NextProtos:     []string{"h2", "http/1.1"},
		MinVersion:     tls.VersionTLS12,
	}
}

func mintLeaf(domain string, caCert *x509.Certificate, caKey *rsa.PrivateKey) (*tls.Certificate, error) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("generate leaf key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	now := time.Now().Add(-1 * time.Hour)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName: domain,
		},
		NotBefore:   now,
		NotAfter:    now.AddDate(1, 0, 0),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:    []string{domain, "*." + domain},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &priv.PublicKey, caKey)
	if err != nil {
		return nil, fmt.Errorf("sign leaf cert for %q: %w", domain, err)
	}
	leafCert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{
		Certificate: [][]byte{der, caCert.Raw},
		PrivateKey:  priv,
		Leaf:        leafCert,
	}, nil
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("generate certificate serial: %w", err)
	}
	return serial, nil
}
