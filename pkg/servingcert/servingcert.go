// Package servingcert serves a TLS key pair from files mounted from a Secret
// and follows their renewal, so a certificate cert-manager renews is served
// without a restart (implementation plan T6.13).
package servingcert

import (
	"crypto/tls"
	"os"
	"sync"
	"time"
)

type keyPair struct {
	certFile, keyFile string

	mu   sync.Mutex
	cert *tls.Certificate
	mod  time.Time
}

// TLSConfig serves the key pair in certFile and keyFile. Every handshake
// checks the certificate file's modification time and loads the pair again
// when it changed. A pair that becomes unreadable keeps the last good one.
func TLSConfig(certFile, keyFile string) (*tls.Config, error) {
	k := &keyPair{certFile: certFile, keyFile: keyFile}
	if _, err := k.get(nil); err != nil {
		return nil, err
	}
	return &tls.Config{GetCertificate: k.get, MinVersion: tls.VersionTLS12}, nil
}

func (k *keyPair) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	fi, err := os.Stat(k.certFile)
	if err == nil && k.cert != nil && fi.ModTime().Equal(k.mod) {
		return k.cert, nil
	}
	if err == nil {
		var pair tls.Certificate
		if pair, err = tls.LoadX509KeyPair(k.certFile, k.keyFile); err == nil {
			k.cert, k.mod = &pair, fi.ModTime()
			return k.cert, nil
		}
	}
	if k.cert != nil {
		return k.cert, nil
	}
	return nil, err
}
