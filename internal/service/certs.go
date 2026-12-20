package service

import (
	"context"
	"crypto/x509"
	"fmt"
	"maps"
	"slices"

	"github.com/ogobrecht/apc/internal/certs"
	"github.com/ogobrecht/apc/internal/config"
)

// MaintainCertificates creates or refreshes project certificates.
func MaintainCertificates(ctx context.Context, project *config.Project, report func(certs.Event)) error {
	leaves := make([]certs.Leaf, 0, len(project.Certificates))
	for _, name := range slices.Sorted(maps.Keys(project.Certificates)) {
		definition := project.Certificates[name]
		algorithm := x509.ECDSA
		if definition.KeyAlgorithm != nil && *definition.KeyAlgorithm == config.CertificateKeyRSA {
			algorithm = x509.RSA
		}
		leaves = append(leaves, certs.Leaf{
			Service:      name,
			Cert:         *definition.CertPath,
			Key:          *definition.KeyPath,
			SANs:         definition.SAN,
			KeyAlgorithm: algorithm,
		})
	}
	if _, err := certs.Maintain(ctx, project.Directory, project.Pod.Name, leaves, report); err != nil {
		return fmt.Errorf("generate project certificates: %w", err)
	}
	return nil
}

// InstallProjectRoot verifies the existing project CA and installs its public certificate.
func InstallProjectRoot(ctx context.Context, project *config.Project, report func(certs.TrustResult)) error {
	root, err := certs.ReadRoot(ctx, project.Directory)
	if err != nil {
		return fmt.Errorf("install project CA: %w", err)
	}
	if err := certs.InstallTrust(ctx, root, report); err != nil {
		return fmt.Errorf("install project CA: %w", err)
	}
	return nil
}
