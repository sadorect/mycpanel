package certs

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"
)

// MaxUpload bounds the PEM text of an uploaded certificate (chain) or key.
const MaxUpload = 64 << 10

// Upload is an uploaded certificate, checked and ready to install.
type Upload struct {
	Chain []byte // leaf first, then intermediates (PEM)
	Key   []byte // PKCS#8 PEM
	Info  Info
	Notes []string
	// Trusted: the chain leads to a trusted root (browsers accept it).
	Trusted bool
}

// UploadError is a problem with the uploaded files (shown to the user).
type UploadError struct{ Msg string }

func (e *UploadError) Error() string { return e.Msg }

func bad(format string, a ...any) error { return &UploadError{fmt.Sprintf(format, a...)} }

// Covers reports whether a certificate for names is valid for host
// (wildcards cover exactly one label).
func Covers(names []string, host string) bool {
	host = strings.ToLower(host)
	for _, n := range names {
		n = strings.ToLower(n)
		if n == host {
			return true
		}
		if strings.HasPrefix(n, "*.") {
			if i := strings.IndexByte(host, '.'); i > 0 && host[i+1:] == n[2:] {
				return true
			}
		}
	}
	return false
}

// ParseUpload checks an uploaded certificate (with or without its chain)
// and private key: PEM, not encrypted, the key matching the certificate,
// valid now, covering domain. The chain is put in order and the key
// re-encoded as PKCS#8. roots nil means the system's trusted roots.
func ParseUpload(certPEM, keyPEM []byte, domain string, now time.Time, roots *x509.CertPool) (*Upload, error) {
	if len(certPEM) > MaxUpload || len(keyPEM) > MaxUpload {
		return nil, bad("the certificate and the key must each be under %d KB", MaxUpload>>10)
	}
	var certs []*x509.Certificate
	rest := certPEM
	for {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			break
		}
		if blk.Type != "CERTIFICATE" {
			if strings.Contains(blk.Type, "PRIVATE KEY") {
				return nil, bad("the certificate field holds a private key: put the key in the key field")
			}
			continue
		}
		c, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			return nil, bad("a certificate in the upload cannot be read: %v", err)
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return nil, bad("no certificate found: paste the PEM text starting with -----BEGIN CERTIFICATE-----")
	}
	if len(certs) > 10 {
		return nil, bad("at most 10 certificates (the certificate and its intermediates)")
	}
	key, err := parseKey(keyPEM)
	if err != nil {
		return nil, err
	}
	pub, ok := key.Public().(interface{ Equal(crypto.PublicKey) bool })
	if !ok {
		return nil, bad("unsupported key type")
	}
	leafIdx := -1
	for i, c := range certs {
		if pub.Equal(c.PublicKey) {
			leafIdx = i
			break
		}
	}
	if leafIdx < 0 {
		return nil, bad("the private key does not belong to the certificate (or to any certificate in the upload)")
	}
	leaf := certs[leafIdx]
	switch k := key.(type) {
	case *rsa.PrivateKey:
		if k.N.BitLen() < 2048 {
			return nil, bad("the RSA key has %d bits; at least 2048 are needed", k.N.BitLen())
		}
	case ed25519.PrivateKey:
		return nil, bad("Ed25519 certificates are not accepted by browsers; use an RSA or ECDSA certificate")
	}
	if now.Before(leaf.NotBefore) {
		return nil, bad("the certificate is not valid before %s", leaf.NotBefore.UTC().Format(time.RFC1123))
	}
	if !now.Before(leaf.NotAfter) {
		return nil, bad("the certificate expired on %s", leaf.NotAfter.UTC().Format(time.RFC1123))
	}
	// (self-signed certificates made with openssl req -x509 are marked as CAs too)
	if leaf.IsCA && !bytes.Equal(leaf.RawIssuer, leaf.RawSubject) {
		return nil, bad("the key belongs to a CA certificate, not to a server certificate")
	}
	names := leaf.DNSNames
	if !Covers(names, domain) {
		return nil, bad("the certificate is for %s, not for %s", strings.Join(names, ", "), domain)
	}

	// order: leaf, then each issuer found in the upload
	ordered := []*x509.Certificate{leaf}
	used := map[int]bool{leafIdx: true}
	for cur := leaf; ; {
		next := -1
		for i, c := range certs {
			if !used[i] && bytes.Equal(cur.RawIssuer, c.RawSubject) && cur.CheckSignatureFrom(c) == nil {
				next = i
				break
			}
		}
		if next < 0 {
			break
		}
		used[next] = true
		cur = certs[next]
		if bytes.Equal(cur.RawIssuer, cur.RawSubject) {
			break // a root: clients have their own, it need not be sent
		}
		ordered = append(ordered, cur)
	}
	up := &Upload{}
	if len(used) < len(certs) {
		up.Notes = append(up.Notes, fmt.Sprintf("%d certificate(s) in the upload are not part of this certificate's chain and were left out", len(certs)-len(used)))
	}
	inter := x509.NewCertPool()
	for _, c := range ordered[1:] {
		inter.AddCert(c)
	}
	_, verr := leaf.Verify(x509.VerifyOptions{DNSName: domain, Intermediates: inter, Roots: roots, CurrentTime: now})
	up.Trusted = verr == nil
	if err := verr; err != nil {
		var ua x509.UnknownAuthorityError
		if errors.As(err, &ua) {
			up.Notes = append(up.Notes, "the certificate does not chain to a publicly trusted CA (self-signed, a private CA, or an intermediate certificate is missing): browsers will warn")
		} else {
			up.Notes = append(up.Notes, "browsers may not accept this certificate: "+err.Error())
		}
	}
	if left := leaf.NotAfter.Sub(now); left < 30*24*time.Hour {
		up.Notes = append(up.Notes, fmt.Sprintf("the certificate expires in %d days, and uploaded certificates are not renewed automatically", int(left.Hours()/24)))
	}
	for _, c := range ordered {
		up.Chain = append(up.Chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	up.Key = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	up.Info = infoOf(leaf)
	return up, nil
}

func parseKey(b []byte) (crypto.Signer, error) {
	rest := b
	for {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			return nil, bad("no private key found: paste the PEM text starting with -----BEGIN PRIVATE KEY----- (or RSA/EC PRIVATE KEY)")
		}
		if blk.Type == "ENCRYPTED PRIVATE KEY" || blk.Headers["Proc-Type"] != "" {
			return nil, bad("the private key is protected by a passphrase; remove it first (openssl pkey -in key.pem -out plain.pem)")
		}
		var k any
		var err error
		switch blk.Type {
		case "PRIVATE KEY":
			k, err = x509.ParsePKCS8PrivateKey(blk.Bytes)
		case "RSA PRIVATE KEY":
			k, err = x509.ParsePKCS1PrivateKey(blk.Bytes)
		case "EC PRIVATE KEY":
			k, err = x509.ParseECPrivateKey(blk.Bytes)
		case "CERTIFICATE":
			return nil, bad("the key field holds a certificate: put the private key there")
		default:
			continue // e.g. EC PARAMETERS before the key
		}
		if err != nil {
			return nil, bad("the private key cannot be read: %v", err)
		}
		switch k := k.(type) {
		case *rsa.PrivateKey, *ecdsa.PrivateKey, ed25519.PrivateKey:
			return k.(crypto.Signer), nil
		}
		return nil, bad("unsupported private key type")
	}
}

func infoOf(c *x509.Certificate) Info {
	issuer := c.Issuer.CommonName
	if len(c.Issuer.Organization) > 0 {
		issuer = c.Issuer.Organization[0] + " " + issuer
	}
	return Info{Names: c.DNSNames, Issuer: strings.TrimSpace(issuer), NotBefore: c.NotBefore, NotAfter: c.NotAfter}
}

// Install installs a checked upload for domain.
func (m *Manager) Install(domain string, up *Upload) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.install(domain, up.Chain, up.Key)
}
