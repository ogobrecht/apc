package certs

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"
)

const (
	caLifetime        = 9999 * 24 * time.Hour
	leafLifetime      = 90 * 24 * time.Hour
	leafRenewalWindow = 30 * 24 * time.Hour
)

type material struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func parsePair(certPEM, keyPEM []byte) material {
	certBlock, rest := pem.Decode(certPEM)
	if certBlock == nil || certBlock.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return material{}
	}
	keyBlock, rest := pem.Decode(keyPEM)
	if keyBlock == nil || keyBlock.Type != "EC PRIVATE KEY" || len(bytes.TrimSpace(rest)) != 0 {
		return material{}
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return material{}
	}
	key, err := x509.ParseECPrivateKey(keyBlock.Bytes)
	if err != nil || key.Curve != elliptic.P256() || !key.PublicKey.Equal(cert.PublicKey) {
		return material{}
	}
	return material{cert, key}
}

func validCA(pair material, now time.Time) bool {
	cert := pair.cert
	return cert != nil && cert.IsCA && cert.BasicConstraintsValid &&
		cert.KeyUsage&x509.KeyUsageCertSign != 0 && len(cert.UnhandledCriticalExtensions) == 0 &&
		bytes.Equal(cert.RawIssuer, cert.RawSubject) && cert.CheckSignatureFrom(cert) == nil &&
		cert.NotAfter.Sub(cert.NotBefore) == caLifetime &&
		!now.Before(cert.NotBefore) && now.Before(cert.NotAfter)
}

func reusableLeaf(pair, ca material, dns []string, ips []net.IP, now time.Time) bool {
	cert := pair.cert
	if cert == nil || cert.IsCA || cert.KeyUsage&x509.KeyUsageDigitalSignature == 0 ||
		cert.NotAfter.Sub(cert.NotBefore) != leafLifetime || cert.NotAfter.Sub(now) <= leafRenewalWindow ||
		len(cert.EmailAddresses) != 0 || len(cert.URIs) != 0 {
		return false
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now}); err != nil {
		return false
	}
	return slices.Equal(dns, dnsSet(cert.DNSNames)) && slices.EqualFunc(ips, ipSet(cert.IPAddresses), net.IP.Equal)
}

func dnsSet(names []string) []string {
	set := make([]string, len(names))
	for i, name := range names {
		set[i] = strings.ToLower(name)
	}
	slices.Sort(set)
	return slices.Compact(set)
}

func ipSet(ips []net.IP) []net.IP {
	for i, ip := range ips {
		ips[i] = ip.To16()
	}
	slices.SortFunc(ips, func(a, b net.IP) int { return bytes.Compare(a, b) })
	return slices.CompactFunc(ips, net.IP.Equal)
}

func desiredSANs(service string, extra []string) ([]string, []net.IP) {
	dns := []string{"localhost", service}
	ips := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	for _, name := range extra {
		if addr, err := netip.ParseAddr(name); err == nil {
			ips = append(ips, net.IP(addr.AsSlice()))
		} else {
			dns = append(dns, name)
		}
	}
	return dnsSet(dns), ipSet(ips)
}

func issue(now time.Time, name string, dns []string, ips []net.IP, ca material) ([2][]byte, error) {
	var result [2][]byte
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return result, err
	}
	template := &x509.Certificate{
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             now,
		NotAfter:              now.Add(leafLifetime),
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              dns,
		IPAddresses:           ips,
	}
	if ca.cert == nil {
		template.IsCA = true
		template.MaxPathLenZero = true
		template.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageCRLSign
		template.ExtKeyUsage = nil
		template.NotAfter = now.Add(caLifetime)
		ca = material{template, key}
	}
	certDER, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return result, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return result, err
	}
	result[certRole] = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	result[keyRole] = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return result, nil
}
