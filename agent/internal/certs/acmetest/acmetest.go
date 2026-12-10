// Package acmetest is a minimal ACME (RFC 8555) certificate authority for
// tests and local development. It really validates HTTP-01 challenges by
// fetching the token over HTTP and DNS-01 challenges by looking up the TXT
// record (wildcard names need DNS-01), but it does not verify JWS signatures and
// keeps everything in memory: never use it for anything but testing.
package acmetest

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

type CA struct {
	// HTTPAddr is where challenges are fetched (host:port), with the
	// domain as Host header; empty means <domain>:80.
	HTTPAddr string
	// LookupTXT answers DNS-01 lookups; nil means DNSAddr, or the system
	// resolver when DNSAddr is empty too.
	LookupTXT func(name string) ([]string, error)
	// DNSAddr is a DNS server (host:port) asked for DNS-01 records.
	DNSAddr string
	// Lifetime of issued certificates (90 days by default).
	Lifetime time.Duration
	BaseURL  string // set by Handler's caller, e.g. httptest server URL

	mu      sync.Mutex
	key     *ecdsa.PrivateKey
	root    *x509.Certificate
	rootDER []byte
	seq     int
	jwks    map[string]map[string]any // account URL -> JWK
	orders  map[string]*order
	authzs  map[string]*authz
	certs   map[string][]byte
	Issued  []string // first name of each issued certificate
}

type order struct {
	ID, Status, Account, CertURL string
	Names                        []string
	Authz                        []string
}

type authz struct {
	ID, Domain, Token, Status, Order string
	Wildcard                         bool
}

func New() (*CA, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mycpanel test CA (acmetest)"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(10 * 365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		return nil, err
	}
	root, _ := x509.ParseCertificate(der)
	return &CA{key: k, root: root, rootDER: der, jwks: map[string]map[string]any{}, orders: map[string]*order{},
		authzs: map[string]*authz{}, certs: map[string][]byte{}}, nil
}

// RootPEM is the CA certificate clients should trust.
func (c *CA) RootPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.rootDER})
}

func (c *CA) next(prefix string) string {
	c.seq++
	return fmt.Sprintf("%s/%s/%d", c.BaseURL, prefix, c.seq)
}

type jws struct {
	Protected string `json:"protected"`
	Payload   string `json:"payload"`
}

func b64(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }

func (c *CA) Handler() http.Handler {
	mux := http.NewServeMux()
	nonce := func(w http.ResponseWriter) {
		b := make([]byte, 12)
		rand.Read(b)
		w.Header().Set("Replay-Nonce", base64.RawURLEncoding.EncodeToString(b))
		w.Header().Set("Cache-Control", "no-store")
	}
	reply := func(w http.ResponseWriter, code int, loc string, v any) {
		nonce(w)
		if loc != "" {
			w.Header().Set("Location", loc)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	problem := func(w http.ResponseWriter, code int, typ, detail string) {
		nonce(w)
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]any{"type": "urn:ietf:params:acme:error:" + typ, "detail": detail, "status": code})
	}
	read := func(r *http.Request) (hdr map[string]any, payload []byte, err error) {
		var j jws
		if err = json.NewDecoder(r.Body).Decode(&j); err != nil {
			return
		}
		ph, err := b64(j.Protected)
		if err != nil {
			return
		}
		if err = json.Unmarshal(ph, &hdr); err != nil {
			return
		}
		payload, err = b64(j.Payload)
		return
	}

	mux.HandleFunc("/dir", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, "", map[string]any{"newNonce": c.BaseURL + "/nonce", "newAccount": c.BaseURL + "/account",
			"newOrder": c.BaseURL + "/order", "revokeCert": c.BaseURL + "/revoke", "keyChange": c.BaseURL + "/keychange"})
	})
	mux.HandleFunc("/nonce", func(w http.ResponseWriter, r *http.Request) { nonce(w); w.WriteHeader(200) })
	mux.HandleFunc("/account", func(w http.ResponseWriter, r *http.Request) {
		hdr, _, err := read(r)
		if err != nil {
			problem(w, 400, "malformed", err.Error())
			return
		}
		jwk, _ := hdr["jwk"].(map[string]any)
		c.mu.Lock()
		defer c.mu.Unlock()
		for u, k := range c.jwks {
			if fmt.Sprint(k) == fmt.Sprint(jwk) {
				reply(w, 200, u, map[string]any{"status": "valid"})
				return
			}
		}
		u := c.next("acct")
		c.jwks[u] = jwk
		reply(w, 201, u, map[string]any{"status": "valid"})
	})
	mux.HandleFunc("/order", func(w http.ResponseWriter, r *http.Request) {
		hdr, payload, err := read(r)
		if err != nil {
			problem(w, 400, "malformed", err.Error())
			return
		}
		var req struct {
			Identifiers []struct{ Type, Value string } `json:"identifiers"`
		}
		json.Unmarshal(payload, &req)
		c.mu.Lock()
		defer c.mu.Unlock()
		o := &order{Status: "pending", Account: fmt.Sprint(hdr["kid"])}
		o.ID = c.next("o")
		for _, id := range req.Identifiers {
			o.Names = append(o.Names, id.Value)
			tok := make([]byte, 24)
			rand.Read(tok)
			a := &authz{ID: c.next("authz"), Domain: strings.TrimPrefix(id.Value, "*."), Wildcard: strings.HasPrefix(id.Value, "*."),
				Token: base64.RawURLEncoding.EncodeToString(tok), Status: "pending", Order: o.ID}
			c.authzs[a.ID] = a
			o.Authz = append(o.Authz, a.ID)
		}
		c.orders[o.ID] = o
		reply(w, 201, o.ID, c.orderJSON(o))
	})
	mux.HandleFunc("/o/", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		o := c.orders[c.BaseURL+r.URL.Path]
		if o == nil {
			problem(w, 404, "malformed", "no such order")
			return
		}
		reply(w, 200, "", c.orderJSON(o))
	})
	mux.HandleFunc("/authz/", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		a := c.authzs[c.BaseURL+r.URL.Path]
		if a == nil {
			problem(w, 404, "malformed", "no such authorization")
			return
		}
		reply(w, 200, "", c.authzJSON(a))
	})
	mux.HandleFunc("/chal/", func(w http.ResponseWriter, r *http.Request) {
		hdr, _, err := read(r)
		if err != nil {
			problem(w, 400, "malformed", err.Error())
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/chal/")
		viaDNS := strings.HasSuffix(path, "/dns")
		c.mu.Lock()
		a := c.authzs[c.BaseURL+"/authz/"+strings.TrimSuffix(path, "/dns")]
		jwk := c.jwks[fmt.Sprint(hdr["kid"])]
		c.mu.Unlock()
		if a == nil || jwk == nil {
			problem(w, 404, "malformed", "no such challenge or account")
			return
		}
		want := a.Token + "." + thumbprint(jwk)
		var ok bool
		if viaDNS {
			h := sha256.Sum256([]byte(want))
			vals, err := c.lookupTXT("_acme-challenge." + a.Domain)
			for _, v := range vals {
				ok = ok || (err == nil && v == base64.RawURLEncoding.EncodeToString(h[:]))
			}
		} else if !a.Wildcard {
			got, verr := c.fetch(a.Domain, a.Token)
			ok = verr == nil && got == want
		}
		c.mu.Lock()
		if ok {
			a.Status = "valid"
		} else {
			a.Status = "invalid"
		}
		c.mu.Unlock()
		// Like a real CA: accept the request, report the outcome on the authorization.
		if viaDNS {
			reply(w, 200, "", c.dnsChalJSON(a))
		} else {
			reply(w, 200, "", c.chalJSON(a))
		}
	})
	mux.HandleFunc("/finalize/", func(w http.ResponseWriter, r *http.Request) {
		_, payload, err := read(r)
		if err != nil {
			problem(w, 400, "malformed", err.Error())
			return
		}
		var req struct {
			CSR string `json:"csr"`
		}
		json.Unmarshal(payload, &req)
		der, _ := b64(req.CSR)
		csr, err := x509.ParseCertificateRequest(der)
		if err != nil {
			problem(w, 400, "badCSR", err.Error())
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		o := c.orders[c.BaseURL+"/o/"+strings.TrimPrefix(r.URL.Path, "/finalize/")]
		if o == nil || c.status(o) != "ready" {
			problem(w, 403, "orderNotReady", "order is not ready")
			return
		}
		life := c.Lifetime
		if life == 0 {
			life = 90 * 24 * time.Hour
		}
		c.seq++
		tpl := &x509.Certificate{SerialNumber: big.NewInt(int64(c.seq)), Subject: pkix.Name{CommonName: o.Names[0]}, DNSNames: o.Names,
			NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(life),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		cert, err := x509.CreateCertificate(rand.Reader, tpl, c.root, csr.PublicKey, crypto.Signer(c.key))
		if err != nil {
			problem(w, 500, "serverInternal", err.Error())
			return
		}
		o.CertURL = c.next("cert")
		c.certs[o.CertURL] = append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), c.RootPEM()...)
		o.Status = "valid"
		c.Issued = append(c.Issued, o.Names[0])
		reply(w, 200, o.ID, c.orderJSON(o))
	})
	mux.HandleFunc("/cert/", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		b := c.certs[c.BaseURL+r.URL.Path]
		if b == nil {
			problem(w, 404, "malformed", "no such certificate")
			return
		}
		nonce(w)
		w.Header().Set("Content-Type", "application/pem-certificate-chain")
		w.Write(b)
	})
	return mux
}

func (c *CA) fetch(domain, token string) (string, error) {
	addr := c.HTTPAddr
	if addr == "" {
		addr = net.JoinHostPort(domain, "80")
	}
	req, _ := http.NewRequest("GET", "http://"+addr+"/.well-known/acme-challenge/"+token, nil)
	req.Host = domain
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != 200 {
		return string(b), fmt.Errorf("fetching challenge for %s: HTTP %d", domain, resp.StatusCode)
	}
	return strings.TrimSpace(string(b)), nil
}

func (c *CA) lookupTXT(name string) ([]string, error) {
	if c.LookupTXT != nil {
		return c.LookupTXT(name)
	}
	r := net.DefaultResolver
	if c.DNSAddr != "" {
		r = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, c.DNSAddr)
		}}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return r.LookupTXT(ctx, name)
}

func (c *CA) status(o *order) string {
	if o.Status == "valid" {
		return "valid"
	}
	for _, id := range o.Authz {
		switch c.authzs[id].Status {
		case "invalid":
			return "invalid"
		case "pending":
			return "pending"
		}
	}
	return "ready"
}

func (c *CA) orderJSON(o *order) map[string]any {
	ids := []map[string]string{}
	for _, n := range o.Names {
		ids = append(ids, map[string]string{"type": "dns", "value": n})
	}
	m := map[string]any{"status": c.status(o), "identifiers": ids, "authorizations": o.Authz,
		"finalize": c.BaseURL + "/finalize/" + strings.TrimPrefix(o.ID, c.BaseURL+"/o/")}
	if o.CertURL != "" {
		m["certificate"] = o.CertURL
	}
	return m
}

func (c *CA) chalJSON(a *authz) map[string]any {
	return map[string]any{"type": "http-01", "url": c.BaseURL + "/chal/" + strings.TrimPrefix(a.ID, c.BaseURL+"/authz/"), "token": a.Token, "status": a.Status}
}

func (c *CA) dnsChalJSON(a *authz) map[string]any {
	return map[string]any{"type": "dns-01", "url": c.BaseURL + "/chal/" + strings.TrimPrefix(a.ID, c.BaseURL+"/authz/") + "/dns", "token": a.Token, "status": a.Status}
}

func (c *CA) authzJSON(a *authz) map[string]any {
	chals := []any{c.dnsChalJSON(a)}
	if !a.Wildcard {
		chals = append([]any{c.chalJSON(a)}, chals...)
	}
	return map[string]any{"status": a.Status, "identifier": map[string]string{"type": "dns", "value": a.Domain}, "wildcard": a.Wildcard,
		"challenges": chals, "expires": time.Now().Add(time.Hour).Format(time.RFC3339)}
}

// thumbprint is the RFC 7638 JWK thumbprint (EC or RSA keys).
func thumbprint(jwk map[string]any) string {
	var s string
	if jwk["kty"] == "EC" {
		s = fmt.Sprintf(`{"crv":%q,"kty":"EC","x":%q,"y":%q}`, jwk["crv"], jwk["x"], jwk["y"])
	} else {
		s = fmt.Sprintf(`{"e":%q,"kty":"RSA","n":%q}`, jwk["e"], jwk["n"])
	}
	h := sha256.Sum256([]byte(s))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// ServerCert issues a TLS certificate for the CA's own listener (host:port).
func (c *CA) ServerCert(listen string) (tls.Certificate, error) {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return tls.Certificate{}, err
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(host); ip != nil {
		tpl.IPAddresses = []net.IP{ip}
	} else {
		tpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, c.root, &k.PublicKey, c.key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der, c.rootDER}, PrivateKey: k}, nil
}
