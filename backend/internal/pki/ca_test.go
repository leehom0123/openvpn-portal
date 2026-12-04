package pki

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func newTestCA(t *testing.T) (*CA, string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "portal-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath := filepath.Join(dir, "ca.crt")
	keyPath := filepath.Join(dir, "ca.key")
	certPem := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPem := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(certPath, certPem, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPem, 0o644); err != nil {
		t.Fatal(err)
	}
	ca, err := LoadCA(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	return ca, certPath, keyPath
}

func TestIssueAndChain(t *testing.T) {
	ca, certPath, _ := newTestCA(t)
	res, err := ca.Issue("my-laptop--user.a", time.Hour, false)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode([]byte(res.CertPEM))
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if cert.Subject.CommonName != "my-laptop--user.a" {
		t.Fatalf("CN 错误: %s", cert.Subject.CommonName)
	}
	roots := x509.NewCertPool()
	pemBytes, _ := os.ReadFile(certPath)
	if !roots.AppendCertsFromPEM(pemBytes) {
		t.Fatal("根证书载入失败")
	}
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots:     roots,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Fatalf("链路校验失败: %v", err)
	}
	// 私钥与证书配对
	kBlock, _ := pem.Decode([]byte(res.KeyPEM))
	k, err := x509.ParsePKCS8PrivateKey(kBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey := k.(*rsa.PrivateKey)
	if !rsaKey.PublicKey.Equal(cert.PublicKey) {
		t.Fatal("私钥与证书不配对")
	}
}

func TestCRLContains(t *testing.T) {
	ca, _, _ := newTestCA(t)
	a, _ := ca.Issue("a--sub", time.Hour, false)
	b, _ := ca.Issue("b--sub", time.Hour, true)
	crlPath := filepath.Join(t.TempDir(), "crl.pem")
	if err := ca.WriteCRL(crlPath, []RevokedSerial{
		{SerialHex: a.Serial, At: time.Now(), Reason: "revoke"},
		{SerialHex: b.Serial, At: time.Now(), Reason: "superseded"},
	}, time.Hour); err != nil {
		t.Fatal(err)
	}
	pemBytes, _ := os.ReadFile(crlPath)
	lst, err := ParseCRLPEM(string(pemBytes))
	if err != nil {
		t.Fatal(err)
	}
	if err := lst.CheckSignatureFrom(ca.cert); err != nil {
		t.Fatalf("CRL 验签失败: %v", err)
	}
	seen := map[string]int{}
	for _, e := range lst.RevokedCertificateEntries {
		seen[e.SerialNumber.Text(16)] = e.ReasonCode
	}
	if _, ok := seen[a.Serial]; !ok {
		t.Fatal("缺少吊销序列 a")
	}
	if seen[b.Serial] != 9 {
		t.Fatalf("b 的原因码应为 superseded(9): %d", seen[b.Serial])
	}
}
