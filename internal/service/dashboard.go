package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
)

// DashboardInspector reads the Podman observations shown in the dashboard.
type DashboardInspector interface {
	ServiceInspector
	ImageExists(context.Context, string) (bool, error)
}

// Dashboard provides read-only queries for one configured project.
type Dashboard struct {
	adapter DashboardInspector
	project *config.Project
}

// DashboardView identifies a group of resources refreshed together.
type DashboardView int

// Dashboard views in navigation order.
const (
	ServicesView DashboardView = iota
	ImagesView
	PortsView
	CertificatesView
	DownloadsView
	CommandsView
	DashboardViewCount
)

// DashboardSnapshot describes the configured project and its observed state.
type DashboardSnapshot struct {
	PodName   string
	PodStatus string
	PodErr    error
	Views     [DashboardViewCount]DashboardObservation
}

// DashboardObservation holds the rows and any observation error for a view.
type DashboardObservation struct {
	Rows []DashboardRow
	Err  error
}

// DashboardRow describes a resource. ID is stable across refreshes in its view.
type DashboardRow struct {
	ID      string
	Name    string
	Status  string
	Details map[string]any
}

func dashboardRow(name, status string, details map[string]any) DashboardRow {
	return DashboardRow{ID: name, Name: name, Status: status, Details: details}
}

// NewDashboard binds dashboard queries to a validated project and Podman backend.
func NewDashboard(adapter DashboardInspector, project *config.Project) Dashboard {
	return Dashboard{adapter: adapter, project: project}
}

// Configured returns the project's resources before runtime inspection.
func (d Dashboard) Configured() DashboardSnapshot {
	snapshot := d.configured()
	d.redactSnapshot(&snapshot)
	return snapshot
}

func (d Dashboard) configured() DashboardSnapshot {
	snapshot := DashboardSnapshot{PodName: d.project.Pod.Name, PodStatus: "unknown"}
	for _, name := range sortedServiceNames(d.project) {
		snapshot.Views[ServicesView].Rows = append(snapshot.Views[ServicesView].Rows, dashboardRow(name, "unknown", nil))
	}
	d.configureResources(&snapshot)
	return snapshot
}

// Refresh reads independent observations, preserving configured rows and reporting
// errors for the affected views. Confirmed absence is represented as missing.
func (d Dashboard) Refresh(ctx context.Context) DashboardSnapshot {
	snapshot := d.configured()
	d.observePod(ctx, &snapshot)
	d.observeImages(ctx, &snapshot.Views[ImagesView])
	d.observeFileOutputs(ctx, &snapshot)
	d.redactSnapshot(&snapshot)
	return snapshot
}

func (d Dashboard) redactSnapshot(snapshot *DashboardSnapshot) {
	snapshot.PodName = d.project.DiagnosticText(snapshot.PodName)
	snapshot.PodErr = d.project.DiagnosticError(snapshot.PodErr)
	for viewID := range snapshot.Views {
		view := &snapshot.Views[viewID]
		view.Err = d.project.DiagnosticError(view.Err)
		for j := range view.Rows {
			row := &view.Rows[j]
			if viewID == int(ImagesView) || viewID == int(PortsView) {
				row.Name = d.project.DiagnosticText(row.Name)
			}
			if viewID == int(CommandsView) {
				row.Status = d.project.DiagnosticText(row.Status)
			}
			for key, value := range row.Details {
				switch value := value.(type) {
				case string:
					row.Details[key] = d.project.DiagnosticText(value)
				case []string:
					values := make([]string, len(value))
					for i, text := range value {
						values[i] = d.project.DiagnosticText(text)
					}
					row.Details[key] = values
				case int:
					text := strconv.Itoa(value)
					if redacted := d.project.DiagnosticText(text); redacted != text {
						row.Details[key] = redacted
					}
				}
			}
		}
	}
}

func (d Dashboard) observePod(ctx context.Context, snapshot *DashboardSnapshot) {
	services := &snapshot.Views[ServicesView]
	ports := &snapshot.Views[PortsView]
	pod, err := verifyProjectPod(ctx, d.adapter, d.project)
	if errors.Is(err, podman.ErrPodMissing) {
		snapshot.PodStatus = "missing"
		for i := range services.Rows {
			services.Rows[i].Status = "missing"
		}
		return
	}
	if err != nil {
		snapshot.PodErr, services.Err, ports.Err = err, err, err
		return
	}
	snapshot.PodStatus = pod.inspection.State
	if snapshot.PodStatus == "" {
		snapshot.PodStatus = "present"
	}

	d.observeServices(ctx, pod, services)
	observed, err := dashboardPublishedPorts(pod.inspection)
	ports.Rows = append(ports.Rows, observed...)
	ports.Err = err
}

func (d Dashboard) observeServices(ctx context.Context, pod verifiedPod, services *DashboardObservation) {
	var failures []error
	for i := range services.Rows {
		if err := ctx.Err(); err != nil {
			failures = append(failures, err)
			break
		}
		row := &services.Rows[i]
		container, err := pod.inspectService(ctx, d.adapter, row.Name)
		switch {
		case errors.Is(err, podman.ErrContainerMissing):
			row.Status = "missing"
			continue
		case err != nil:
			failures = append(failures, err)
			continue
		}
		status, err := container.Status()
		if err != nil {
			failures = append(failures, fmt.Errorf("service %q: %w", row.Name, err))
			continue
		}
		row.Status = status
	}
	services.Err = errors.Join(failures...)
}

// Inspect returns one Service's original JSON after fresh pod selection and membership checks.
func (d Dashboard) Inspect(ctx context.Context, name string) (json.RawMessage, error) {
	objects, _, err := InspectProjectServices(ctx, d.adapter, d.project, []string{name})
	if err != nil {
		return nil, d.project.DiagnosticError(err)
	}
	// A successful explicit selection returns one object per requested Service.
	return objects[0], nil
}
