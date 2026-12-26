package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
)

func TestCustomCommandRejectsMissingArgumentsBeforeBackendAccess(t *testing.T) {
	target := "web"
	command := config.Command{
		Name:      "run-local",
		Command:   []string{"echo", "fixed"},
		Arguments: []string{"<first value>", "<second value>", "[--flag]"},
		Service:   &target,
	}
	backend := &customCommandBackend{}
	code, err := RunCustomCommand(t.Context(), backend, &config.Project{}, command, []string{""}, CommandStreams{})

	if backend.inspections != 0 {
		t.Errorf("pod inspections = %d, want 0", backend.inspections)
	}
	var missing *MissingCommandArgumentsError
	if code != 0 || !errors.As(err, &missing) || !slices.Equal(missing.Labels, []string{"<second value>"}) {
		t.Fatalf("want preflight error for <second value>, got exit status %d and error %v", code, err)
	}
}

type customCommandBackend struct {
	CommandExecutor
	inspections int
}

func (b *customCommandBackend) InspectPod(context.Context, string) (podman.PodInspection, error) {
	b.inspections++
	return podman.PodInspection{}, errors.New("unexpected pod inspection")
}
