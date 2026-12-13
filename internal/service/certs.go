package service

import (
	"context"
	"maps"
	"slices"

	"github.com/ogobrecht/apc/internal/certs"
	"github.com/ogobrecht/apc/internal/config"
)

// GenerateCertificates maintains project certificates independently of Podman.
func GenerateCertificates(ctx context.Context, project *config.Project, report func(certs.Event)) error {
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
	return certs.Maintain(ctx, project.Directory, leaves, report)
}
