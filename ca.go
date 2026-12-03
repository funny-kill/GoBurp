package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// CA 负责动态签发 MITM 所需的服务端证书
type CA struct {
	CertPath string
	KeyPath  string
	Dir      string

	cert   *x509.Certificate
	key    crypto.Signer
	der    []byte
	pemCRT []byte

	mu    sync.Mutex
	cache map[string]*tls.Certificate
}

func LoadOrCreateCA(dir string) (*CA, error) {
	ca := &CA{Dir: dir, cache: map[string]*tls.Certificate{}}
	ca.CertPath = filepath.Join(dir, "goburp-ca.crt")
	ca.KeyPath = filepath.Join(dir, "goburp-ca.key")

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}

	if certPEM, err1 := os.ReadFile(ca.CertPath); err1 == nil {
		if keyPEM, err2 := os.ReadFile(ca.KeyPath); err2 == nil {
			if err := ca.load(certPEM, keyPEM); err == nil {
				return ca, nil
			}
		}
	}
	if err := ca.generateRSA(); err != nil {
		return nil, err
	}
	return ca, nil
}

func (ca *CA) load(certPEM, keyPEM []byte) error {
	cb, _ := pem.Decode(certPEM)
	if cb == nil {
		return errors.New("CA 证书解析失败")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return err
	}
	kb, _ := pem.Decode(keyPEM)
	if kb == nil {
		return errors.New("CA 私钥解析失败")
	}
	var signer crypto.Signer
	if k, err := x509.ParsePKCS1PrivateKey(kb.Bytes); err == nil {
		signer = k
	} else if k, err := x509.ParsePKCS8PrivateKey(kb.Bytes); err == nil {
		if s, ok := k.(crypto.Signer); ok {
			signer = s
		}
	} else if k, err := x509.ParseECPrivateKey(kb.Bytes); err == nil {
		signer = k
	}
	if signer == nil {
		return errors.New("无法解析 CA 私钥")
	}
	ca.cert = cert
	ca.key = signer
	ca.der = cb.Bytes
	ca.pemCRT = certPEM
	return nil
}

func (ca *CA) generateRSA() error {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "GoBurp Root CA",
			Organization: []string{"GoBurp Proxy"},
		},
		NotBefore:             time.Now().Add(-24 * time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            1,
		SubjectKeyId:          keyID(&key.PublicKey),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})

	if err := os.WriteFile(ca.CertPath, certPEM, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(ca.KeyPath, keyPEM, 0o600); err != nil {
		return err
	}
	ca.cert = cert
	ca.key = key
	ca.der = der
	ca.pemCRT = certPEM
	return nil
}

func keyID(pub *rsa.PublicKey) []byte {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil
	}
	sum := sha1.Sum(der)
	return sum[:]
}

func (ca *CA) CertPEM() []byte { return ca.pemCRT }

// LeafFor 为指定主机名签发（并缓存）叶子证书
func (ca *CA) LeafFor(host string) (*tls.Certificate, error) {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if c, ok := ca.cache[host]; ok {
		return c, nil
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host, Organization: []string{"GoBurp Proxy"}},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     time.Now().AddDate(1, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		SubjectKeyId: keyID(&key.PublicKey),
	}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der, ca.der}, PrivateKey: key}
	ca.cache[host] = c
	return c, nil
}
