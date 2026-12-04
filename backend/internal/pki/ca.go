package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// CA 封装门户签发与 CRL 生成。私钥只在服务端进程内使用，不对外暴露。
type CA struct {
	cert    *x509.Certificate
	key     crypto.Signer
	keyType string // rsa | ecdsa，签发时按类型使用
}

// Cert 返回 CA 证书（公开部分），用于校验外部 CRL 的签名。
func (ca *CA) Cert() *x509.Certificate { return ca.cert }

func LoadCA(certPath, keyPath string) (*CA, error) {
	certPem, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("读取 CA 证书: %w", err)
	}
	block, _ := pem.Decode(certPem)
	if block == nil {
		return nil, fmt.Errorf("CA 证书不是合法 PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("解析 CA 证书: %w", err)
	}
	if !cert.IsCA {
		return nil, fmt.Errorf("证书不是 CA")
	}
	keyPem, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("读取 CA 私钥: %w", err)
	}
	kblock, _ := pem.Decode(keyPem)
	if kblock == nil {
		return nil, fmt.Errorf("CA 私钥不是合法 PEM")
	}
	signer, err := parseSigner(kblock.Bytes)
	if err != nil {
		return nil, err
	}
	if !publicKeyEqual(cert.PublicKey, signer.Public()) {
		return nil, fmt.Errorf("CA 证书与私钥不匹配")
	}
	kt := "rsa"
	if _, ok := signer.(*ecdsa.PrivateKey); ok {
		kt = "ecdsa"
	}
	return &CA{cert: cert, key: signer, keyType: kt}, nil
}

func parseSigner(der []byte) (crypto.Signer, error) {
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		if s, ok := k.(crypto.Signer); ok {
			return s, nil
		}
		return nil, fmt.Errorf("PKCS8 中不是签名密钥")
	}
	if k, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return k, nil
	}
	if k, err := x509.ParseECPrivateKey(der); err == nil {
		return k, nil
	}
	return nil, fmt.Errorf("无法解析 CA 私钥（支持 PKCS8/PKCS1/EC）")
}

func publicKeyEqual(a, b crypto.PublicKey) bool {
	ba, _ := x509.MarshalPKIXPublicKey(a)
	bb, _ := x509.MarshalPKIXPublicKey(b)
	return hex.EncodeToString(ba) == hex.EncodeToString(bb)
}

type IssueResult struct {
	Serial      string
	Fingerprint string // SHA-256 hex 大写
	CertPEM     string
	KeyPEM      string
	NotBefore   time.Time
	NotAfter    time.Time
}

// Issue 为 CN 签发客户端证书；RSA-3072（默认）或 ECDSA P-256。
func (ca *CA) Issue(cn string, ttl time.Duration, ec bool) (*IssueResult, error) {
	var key crypto.Signer
	var err error
	if ec {
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	} else {
		key, err = rsa.GenerateKey(rand.Reader, 3072)
	}
	if err != nil {
		return nil, err
	}
	serialBytes := make([]byte, 16)
	for {
		if _, err = rand.Read(serialBytes); err != nil {
			return nil, err
		}
		serialBytes[0] &= 0x7f
		if new(big.Int).SetBytes(serialBytes).Sign() != 0 {
			break
		}
	}
	serial := new(big.Int).SetBytes(serialBytes)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-5 * time.Minute),
		NotAfter:     time.Now().Add(ttl),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, key.Public(), ca.key)
	if err != nil {
		return nil, fmt.Errorf("签发证书: %w", err)
	}
	certPem := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPem, err := marshalKeyPEM(key)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(der)
	return &IssueResult{
		Serial:      serial.Text(16),
		Fingerprint: fmt.Sprintf("%X", hash),
		CertPEM:     string(certPem),
		KeyPEM:      string(keyPem),
		NotBefore:   tmpl.NotBefore.UTC(),
		NotAfter:    tmpl.NotAfter.UTC(),
	}, nil
}

func marshalKeyPEM(key crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

type RevokedSerial struct {
	SerialHex string
	At        time.Time
	Reason    string // revoke | superseded | imported:<RFC5280 整数值>
}

// WriteCRL 依据给定序列生成 CRL 并原子写入 path。
func (ca *CA) WriteCRL(path string, revoked []RevokedSerial, nextUpdate time.Duration) error {
	crlTmpl := &x509.RevocationList{
		RevokedCertificateEntries: make([]x509.RevocationListEntry, 0, len(revoked)),
		Number:                    big.NewInt(time.Now().Unix()),
		ThisUpdate:                time.Now().Add(-time.Minute),
		NextUpdate:                time.Now().Add(nextUpdate),
	}
	for _, r := range revoked {
		n, ok := new(big.Int).SetString(r.SerialHex, 16)
		if !ok {
			return fmt.Errorf("非法序列号 %q", r.SerialHex)
		}
		// RFC 5280 §5.3.1 整数值：1=keyCompromise，9=superseded；导入条目保留原值
		reason := 1
		switch {
		case r.Reason == "superseded":
			reason = 9
		case strings.HasPrefix(r.Reason, "imported:"):
			if v, err := strconv.Atoi(strings.TrimPrefix(r.Reason, "imported:")); err == nil && v >= 0 && v <= 10 {
				reason = v
			}
		}
		crlTmpl.RevokedCertificateEntries = append(crlTmpl.RevokedCertificateEntries, x509.RevocationListEntry{
			SerialNumber:   n,
			RevocationTime: r.At,
			ReasonCode:     reason,
		})
	}
	der, err := x509.CreateRevocationList(rand.Reader, crlTmpl, ca.cert, ca.key)
	if err != nil {
		return fmt.Errorf("生成 CRL: %w", err)
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der})
	tmp := path + ".tmp"
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// CRL 解析回来校验签名（自测用）
func ParseCRLPEM(s string) (*x509.RevocationList, error) {
	block, _ := pem.Decode([]byte(s))
	if block == nil {
		return nil, fmt.Errorf("不是合法 PEM")
	}
	return x509.ParseRevocationList(block.Bytes)
}
