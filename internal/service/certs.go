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

// CertificateOptions controls trust installation and reporting during certificate maintenance.
type CertificateOptions struct {
	InstallTrust bool
	ReportEvent  func(certs.Event)
	// OnGenerated runs after successful certificate generation and before any trust installation.
	OnGenerated func()
	ReportTrust func(certs.TrustResult)
}

// MaintainCertificates generates project certificates and optionally installs the verified CA.
func MaintainCertificates(ctx context.Context, project *config.Project, options CertificateOptions) error {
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
	root, err := certs.Maintain(ctx, project.Directory, project.Pod.Name, leaves, options.ReportEvent)
	if err != nil {
		return fmt.Errorf("generate project certificates: %w", err)
	}
	if options.OnGenerated != nil {
		options.OnGenerated()
	}
	if !options.InstallTrust {
		return nil
	}
	if err := certs.InstallTrust(ctx, root, options.ReportTrust); err != nil {
		return fmt.Errorf("install project CA: %w", err)
	}
	return nil
}
