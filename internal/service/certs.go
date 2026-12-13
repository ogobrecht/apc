package service

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/ogobrecht/apc/internal/certs"
	"github.com/ogobrecht/apc/internal/config"
)

// MaintainCertificates generates project certificates and optionally installs the verified CA.
func MaintainCertificates(ctx context.Context, project *config.Project, install bool, report func(certs.Event), generated func(), trustReport func(certs.TrustResult)) error {
	leaves := make([]certs.Leaf, 0, len(project.Certificates))
	for _, name := range slices.Sorted(maps.Keys(project.Certificates)) {
		definition := project.Certificates[name]
		leaves = append(leaves, certs.Leaf{
			Service: name,
			Cert:    *definition.CertPath,
			Key:     *definition.KeyPath,
			SANs:    definition.SAN,
		})
	}
	root, err := certs.Maintain(ctx, project.Directory, leaves, report)
	if err != nil {
		return fmt.Errorf("generate project certificates: %w", err)
	}
	if generated != nil {
		generated()
	}
	if install {
		if err := certs.InstallTrust(ctx, root, trustReport); err != nil {
			return fmt.Errorf("install project CA: %w", err)
		}
	}
	return nil
}
