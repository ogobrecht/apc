package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
	"github.com/ogobrecht/apc/internal/safepath"
)

const (
	certificateLabel = "Certificate"
	privateKeyLabel  = "Private key"
	targetLabel      = "Target"
	extractionLabel  = "Extract to"
)

func (d Dashboard) configureResources(snapshot *DashboardSnapshot) {
	images := projectImageUsers(d.project)
	for _, reference := range slices.Sorted(maps.Keys(images)) {
		users := images[reference]
		details := map[string]any{"Image": reference}
		if len(users.services) > 0 {
			details["Services"] = users.services
		}
		if len(users.clients) > 0 {
			details["Clients"] = users.clients
		}
		snapshot.Views[ImagesView].Rows = append(snapshot.Views[ImagesView].Rows, dashboardRow(reference, "unknown", details))
	}

	ports := &snapshot.Views[PortsView]
	addConfiguredPorts(ports, "Service", d.project.Services)
	addConfiguredPorts(ports, "Client", d.project.Clients)
	snapshot.ConfiguredPortCount = len(ports.Rows)
	slices.SortStableFunc(ports.Rows, func(a, b DashboardRow) int { return strings.Compare(a.Name, b.Name) })

	for _, name := range slices.Sorted(maps.Keys(d.project.Certificates)) {
		cert := d.project.Certificates[name]
		details := map[string]any{
			"Service":                  name,
			certificateLabel:           *cert.CertPath,
			privateKeyLabel:            *cert.KeyPath,
			"Configured key algorithm": cert.EffectiveKeyAlgorithm(),
		}
		if len(cert.SAN) > 0 {
			details["Additional SANs"] = cert.SAN
		}
		snapshot.Views[CertificatesView].Rows = append(snapshot.Views[CertificatesView].Rows, dashboardRow(name, "unknown", details))
	}

	for _, name := range slices.Sorted(maps.Keys(d.project.Downloads)) {
		download := d.project.Downloads[name]
		details := map[string]any{
			"Source":       dashboardDownloadSource(download.Source),
			targetLabel:    download.Target,
			"Fetch always": download.FetchAlways,
		}
		if download.ExtractTo != nil {
			details[extractionLabel] = *download.ExtractTo
		}
		snapshot.Views[DownloadsView].Rows = append(snapshot.Views[DownloadsView].Rows, dashboardRow(name, "unknown", details))
	}

	for _, command := range d.project.Commands {
		target := "Host"
		if command.Service != nil {
			target = "Service " + *command.Service
		} else if command.Client != nil {
			target = "Client " + *command.Client
		}
		details := map[string]any{
			"Target":          target,
			"Command entries": DashboardCommandEntries(command.Command),
		}
		if description := strings.Trim(command.DisplayDescription(), "\r\n\v\f\u0085\u2028\u2029"); description != "" {
			details["Description"] = description
		}
		if len(command.Arguments) > 0 {
			details["Argument labels"] = DashboardArgumentLabels(command.Arguments)
		}
		snapshot.Views[CommandsView].Rows = append(snapshot.Views[CommandsView].Rows, dashboardRow(command.Name, target, details))
	}
}

func dashboardDownloadSource(source string) string {
	scheme, _, _ := strings.Cut(source, ":")
	if strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https") {
		// URL credentials and tokens may occur anywhere beyond the origin.
		remote, _ := url.Parse(source) // Configuration already validated the URL.
		return remote.Scheme + "://" + remote.Host
	}
	return source
}

func (d Dashboard) observeImages(ctx context.Context, images *DashboardObservation) {
	var failures []error
	for i := range images.Rows {
		if err := ctx.Err(); err != nil {
			failures = append(failures, err)
			break
		}
		row := &images.Rows[i]
		present, err := d.adapter.ImageExists(ctx, row.Name)
		if err != nil {
			failures = append(failures, fmt.Errorf("check image %q: %w", row.Name, err))
			continue
		}
		row.Status = presence(present)
	}
	images.Err = errors.Join(failures...)
}

func addConfiguredPorts(view *DashboardObservation, kind string, containers map[string]config.Container) {
	for _, name := range slices.Sorted(maps.Keys(containers)) {
		for _, mapping := range containers[name].Ports {
			port, _ := config.ParsePublishedPort(mapping) // Validated by config.Load.
			row := dashboardRow(mapping, "configured", map[string]any{
				"Mapping":                      mapping,
				"Declared by":                  kind + " " + name,
				"Host port assigned by Podman": port.HostFirst == 0,
			})
			row.ID = fmt.Sprintf("configured/%d", len(view.Rows))
			view.Rows = append(view.Rows, row)
		}
	}
}

func dashboardPublishedPorts(pod podman.PodInspection) ([]DashboardRow, error) {
	bindings, err := pod.PublishedPorts()
	if err != nil {
		return nil, err
	}
	var rows []DashboardRow
	for containerPort, addresses := range bindings {
		if !strings.Contains(containerPort, "/") || len(addresses) == 0 {
			return nil, unverifiable("pod ports")
		}
		for _, address := range addresses {
			if address.HostIP == nil || address.HostPort == "" {
				return nil, unverifiable("pod ports")
			}
			host := address.HostPort
			if *address.HostIP != "" {
				host = net.JoinHostPort(*address.HostIP, address.HostPort)
			}
			mapping := host + ":" + containerPort
			port, err := config.ParsePublishedPort(mapping)
			if err != nil ||
				port.ContainerFirst != port.ContainerLast ||
				port.HostFirst != port.HostLast ||
				port.HostFirst == 0 {
				return nil, unverifiable("pod ports")
			}
			row := dashboardRow(mapping, "published", map[string]any{
				"Pod":            pod.Name,
				"Container port": containerPort,
				"Host IP":        *address.HostIP,
				"Host port":      port.HostFirst,
			})
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, func(a, b DashboardRow) int { return strings.Compare(a.Name, b.Name) })
	duplicates := make(map[string]int)
	for i := range rows {
		name := rows[i].Name
		rows[i].ID = "published/" + name + "/" + strconv.Itoa(duplicates[name])
		duplicates[name]++
	}
	return rows, nil
}

func (d Dashboard) observeFileOutputs(ctx context.Context, snapshot *DashboardSnapshot) {
	observeFiles(ctx, &snapshot.Views[CertificatesView], certificateLabel, privateKeyLabel, false,
		func(name string) (string, *string) {
			cert := d.project.Certificates[name]
			return *cert.CertPath, cert.KeyPath
		})
	observeFiles(ctx, &snapshot.Views[DownloadsView], targetLabel, extractionLabel, true,
		func(name string) (string, *string) {
			download := d.project.Downloads[name]
			return download.Target, download.ExtractTo
		})
}

// observeFiles checks a required file and an optional second output per row.
func observeFiles(ctx context.Context, view *DashboardObservation, fileLabel, otherLabel string, otherIsDir bool, paths func(string) (string, *string)) {
	var failures []error
	for i := range view.Rows {
		if err := ctx.Err(); err != nil {
			failures = append(failures, err)
			break
		}
		row := &view.Rows[i]
		filePath, otherPath := paths(row.Name)
		fileStatus, err := dashboardPathStatus(filePath, false)
		row.Details[fileLabel+" status"] = fileStatus
		row.Status = fileStatus
		if otherPath != nil {
			otherStatus, otherErr := dashboardPathStatus(*otherPath, otherIsDir)
			row.Details[otherLabel+" status"] = otherStatus
			err = errors.Join(err, otherErr)
			switch {
			case err != nil:
				row.Status = "unknown"
			case fileStatus != otherStatus:
				row.Status = "incomplete"
			}
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", row.Name, err))
		}
	}
	view.Err = errors.Join(failures...)
}

func dashboardPathStatus(path string, directory bool) (string, error) {
	parent, err := safepath.OpenParent(path, false)
	if errors.Is(err, os.ErrNotExist) {
		return "missing", nil
	}
	if err != nil {
		return "unknown", err
	}
	defer parent.Close()
	entry, err := safepath.ExactEntry(parent, filepath.Base(path))
	if errors.Is(err, os.ErrNotExist) {
		return "missing", nil
	}
	if err != nil {
		return "unknown", err
	}
	if (directory && !entry.IsDir()) || (!directory && !entry.Mode().IsRegular()) {
		return "unknown", fmt.Errorf("unexpected entry type at %q", path)
	}
	return "present", nil
}

func presence(present bool) string {
	if present {
		return "present"
	}
	return "missing"
}
