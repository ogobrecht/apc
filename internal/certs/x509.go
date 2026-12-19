package certs

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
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
	rsaKeyBits        = 3072
)

type material struct {
	cert *x509.Certificate
	key  crypto.Signer
}

func parsePair(certPEM, keyPEM []byte) material {
	certBlock, rest := pem.Decode(certPEM)
	if certBlock == nil || certBlock.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return material{}
	}
	keyBlock, rest := pem.Decode(keyPEM)
	if keyBlock == nil || len(bytes.TrimSpace(rest)) != 0 {
		return material{}
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return material{}
	}
	switch keyBlock.Type {
	case "EC PRIVATE KEY":
		key, err := x509.ParseECPrivateKey(keyBlock.Bytes)
		if err == nil && key.Curve == elliptic.P256() && key.PublicKey.Equal(cert.PublicKey) {
			return material{cert, key}
		}
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
		key, ok := parsed.(*rsa.PrivateKey)
		if err == nil && ok && key.N.BitLen() == rsaKeyBits && key.PublicKey.Equal(cert.PublicKey) {
			return material{cert, key}
		}
	}
	return material{}
}

func validCA(pair material, now time.Time) bool {
	cert := pair.cert
	return cert != nil && cert.PublicKeyAlgorithm == x509.ECDSA && cert.IsCA && cert.BasicConstraintsValid &&
		cert.KeyUsage&x509.KeyUsageCertSign != 0 && len(cert.UnhandledCriticalExtensions) == 0 &&
		bytes.Equal(cert.RawIssuer, cert.RawSubject) && cert.CheckSignatureFrom(cert) == nil &&
		cert.NotAfter.Sub(cert.NotBefore) == caLifetime &&
		!now.Before(cert.NotBefore) && now.Before(cert.NotAfter)
}

func reusableLeaf(pair, ca material, dns []string, ips []net.IP, algorithm x509.PublicKeyAlgorithm, now time.Time) bool {
	cert := pair.cert
	if cert == nil || cert.PublicKeyAlgorithm != algorithm || cert.IsCA || cert.KeyUsage&x509.KeyUsageDigitalSignature == 0 ||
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

func issueRoot(now time.Time, podName string) ([2][]byte, error) {
	const (
		maxCommonNameLength = 64 // RFC 5280, Appendix A.1
		prefix              = "APC project CA ("
		suffix              = ")"
		maxPodNameLength    = maxCommonNameLength - len(prefix) - len(suffix)
	)
	// Validated pod names are ASCII, so byte slicing preserves whole characters.
	if len(podName) > maxPodNameLength {
		podName = podName[:maxPodNameLength]
	}
	return issue(now, prefix+podName+suffix, nil, nil, x509.ECDSA, material{})
}

func issue(now time.Time, name string, dns []string, ips []net.IP, algorithm x509.PublicKeyAlgorithm, ca material) ([2][]byte, error) {
	var result [2][]byte
	key, keyBlock, err := generateKey(algorithm)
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
	certDER, err := x509.CreateCertificate(rand.Reader, template, ca.cert, key.Public(), ca.key)
	if err != nil {
		return result, err
	}
	result[certRole] = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	result[keyRole] = pem.EncodeToMemory(&keyBlock)
	return result, nil
}

func generateKey(algorithm x509.PublicKeyAlgorithm) (crypto.Signer, pem.Block, error) {
	switch algorithm {
	case x509.ECDSA:
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, pem.Block{}, fmt.Errorf("generate ECDSA key: %w", err)
		}
		der, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return nil, pem.Block{}, fmt.Errorf("encode ECDSA key: %w", err)
		}
		return key, pem.Block{Type: "EC PRIVATE KEY", Bytes: der}, nil
	case x509.RSA:
		key, err := rsa.GenerateKey(rand.Reader, rsaKeyBits)
		if err != nil {
			return nil, pem.Block{}, fmt.Errorf("generate RSA key: %w", err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return nil, pem.Block{}, fmt.Errorf("encode RSA key: %w", err)
		}
		return key, pem.Block{Type: "PRIVATE KEY", Bytes: der}, nil
	default:
		return nil, pem.Block{}, fmt.Errorf("unsupported key algorithm %v", algorithm)
	}
}
