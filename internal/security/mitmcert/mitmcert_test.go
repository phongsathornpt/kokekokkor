package mitmcert

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"os"
	"sync"
	"testing"
)

func TestEnsureRootCAAndLeafSigning(t *testing.T) {
	dir := t.TempDir()
	mgr := NewManager(dir)

	regenerated, err := mgr.EnsureRootCA()
	if err != nil {
		t.Fatalf("EnsureRootCA: %v", err)
	}
	if !regenerated {
		t.Fatal("expected initial generation to report regenerated=true")
	}
	if !mgr.CertExists() {
		t.Fatal("expected Root CA files to exist")
	}
	if mgr.IsExpired() {
		t.Fatal("expected newly generated Root CA not to be expired")
	}

	regenerated2, err := mgr.EnsureRootCA()
	if err != nil {
		t.Fatalf("EnsureRootCA second call: %v", err)
	}
	if regenerated2 {
		t.Fatal("expected existing valid Root CA to be reused")
	}

	fp, err := mgr.SHA1Fingerprint()
	if err != nil || len(fp) != 40 {
		t.Fatalf("SHA1Fingerprint = (%q, %v), want 40 hex chars", fp, err)
	}

	leaf, err := mgr.GetCertificate(&tls.ClientHelloInfo{ServerName: "api.individual.githubcopilot.com"})
	if err != nil {
		t.Fatalf("GetCertificate: %v", err)
	}
	if leaf == nil || leaf.Leaf == nil {
		t.Fatal("expected parsed leaf certificate")
	}

	// Verify leaf chains to our Root CA.
	caPEM, err := os.ReadFile(mgr.CertPath())
	if err != nil {
		t.Fatalf("read CA cert: %v", err)
	}
	block, _ := pem.Decode(caPEM)
	caCert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(caCert)
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{
		DNSName: "api.individual.githubcopilot.com",
		Roots:   roots,
	}); err != nil {
		t.Fatalf("leaf certificate verification failed: %v", err)
	}
}

func TestHostMintLocksReleaseWhenIdle(t *testing.T) {
	mgr := NewManager(t.TempDir())
	var entered int
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lock := mgr.acquireHostLock("a.example.com")
			lock.mu.Lock()
			entered++
			lock.mu.Unlock()
			mgr.releaseHostLock("a.example.com", lock)
		}()
	}
	wg.Wait()
	if entered != 8 {
		t.Fatalf("expected 8 lock acquisitions, got %d", entered)
	}
	mgr.mintMu.Lock()
	remaining := len(mgr.mintLock)
	mgr.mintMu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected idle host locks to be released, got %d", remaining)
	}
}
