package pairing

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/walzen-group/continuum-proxy/internal/store"
	"github.com/walzen-group/continuum-proxy/protocol"
)

type Identity struct {
	MachineID  string      `json:"machine_id"`
	Name       string      `json:"name"`
	URL        string      `json:"daemon_url"`
	Generation string      `json:"generation"`
	TLS        *tls.Config `json:"-"`
}

type Options struct {
	Root, URL, Name, Code, Token string
	Mode                         protocol.PairMode
	Client                       *http.Client
	Notify                       func(protocol.PairStartResponse)
}

func (o Options) post(ctx context.Context, step string, body, out any) (bool, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(o.URL, "/")+"/api/v1/proxies/pair/"+step, bytes.NewReader(raw))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if step == "start" && o.Token != "" {
		req.Header.Set("Authorization", "Bearer "+o.Token)
	}
	res, err := o.Client.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusAccepted && step == "complete" {
		return true, nil
	}
	if res.StatusCode/100 != 2 {
		return false, fmt.Errorf("pair %s: %s", step, res.Status)
	}
	return false, json.NewDecoder(res.Body).Decode(out)
}

func Pair(ctx context.Context, o Options) (Identity, error) {
	var id Identity
	u, err := url.Parse(o.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return id, errors.New("pairing requires an HTTPS URL")
	}
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 30 * time.Second}
	}
	start := protocol.PairStartRequest{Mode: o.Mode, MachineName: o.Name, OS: runtime.GOOS, Arch: runtime.GOARCH}
	if err := start.Validate(); err != nil {
		return id, err
	}
	if o.Code == "" {
		var r protocol.PairStartResponse
		if _, err = o.post(ctx, "start", start, &r); err != nil {
			return id, err
		}
		if err = r.Validate(); err != nil {
			return id, err
		}
		if o.Notify != nil {
			o.Notify(r)
		}
		o.Code = r.Code
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, r.ExpiresAt)
		defer cancel()
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return id, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: o.Name}}, key)
	if err != nil {
		return id, err
	}
	req := protocol.PairCompleteRequest{Code: o.Code, CSR: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr}))}
	var resp protocol.PairCompleteResponse
	for {
		pending, err := o.post(ctx, "complete", req, &resp)
		if err != nil {
			return id, err
		}
		if !pending {
			break
		}
		select {
		case <-ctx.Done():
			return id, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	if err := resp.Validate(); err != nil {
		return id, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return id, err
	}
	id = Identity{MachineID: resp.MachineID, Name: o.Name, URL: resp.DaemonURL, Generation: "certs-" + rand.Text()}
	dir := filepath.Join(o.Root, "state", id.Generation)
	for file, b := range map[string][]byte{"client.crt": []byte(resp.ClientCertPEM), "client.key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), "ca.crt": []byte(resp.CACertPEM)} {
		if err := store.Write(filepath.Join(dir, file), b); err != nil {
			return Identity{}, err
		}
	}
	if err := id.loadTLS(o.Root); err != nil {
		os.RemoveAll(dir)
		return Identity{}, err
	}
	b, err := json.Marshal(id)
	if err != nil {
		return Identity{}, err
	}
	return id, store.Write(filepath.Join(o.Root, "state", "pairing.json"), b)
}

func Load(root string) (Identity, error) {
	var id Identity
	b, err := os.ReadFile(filepath.Join(root, "state", "pairing.json"))
	if err != nil {
		return id, err
	}
	if err = json.Unmarshal(b, &id); err != nil {
		return id, err
	}
	err = id.loadTLS(root)
	return id, err
}

func (i *Identity) loadTLS(root string) error {
	u, err := url.Parse(i.URL)
	if err != nil || u.Scheme != "wss" || u.Host == "" || i.Name == "" || i.MachineID == "" || !filepath.IsLocal(i.Generation) {
		return errors.New("invalid pairing identity or WSS endpoint")
	}
	dir := filepath.Join(root, "state", i.Generation)
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "client.crt"), filepath.Join(dir, "client.key"))
	if err != nil {
		return err
	}
	ca, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return errors.New("invalid CA")
	}
	chain := x509.NewCertPool()
	for _, der := range cert.Certificate[1:] {
		c, err := x509.ParseCertificate(der)
		if err != nil {
			return err
		}
		chain.AddCert(c)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return err
	}
	if _, err = leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: chain, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return err
	}
	i.TLS = &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{cert}}
	return nil
}
