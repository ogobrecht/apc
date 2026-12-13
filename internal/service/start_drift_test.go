package service

import (
	"strings"
	"testing"

	"github.com/ogobrecht/apc/internal/podman"
)

func TestVerifyPodPortsMatchesAssignedBindingsAfterFixedPorts(t *testing.T) {
	configured := []string{"8080:80", "80", "53/udp"}
	for _, tt := range []struct {
		name      string
		bindings  string
		wantDrift bool
	}{
		{
			name: "matching fixed and assigned bindings",
			bindings: `"80/tcp":[{"HostIp":"","HostPort":"8080"},{"HostIp":"0.0.0.0","HostPort":"32768"}],
				"53/udp":[{"HostIp":"","HostPort":"32769"}]`,
		},
		{
			name: "missing assigned binding on shared key",
			bindings: `"80/tcp":[{"HostIp":"","HostPort":"8080"}],
				"53/udp":[{"HostIp":"","HostPort":"32769"}]`,
			wantDrift: true,
		},
		{
			name:      "missing assigned binding on separate key",
			bindings:  `"80/tcp":[{"HostIp":"","HostPort":"8080"},{"HostIp":"","HostPort":"32768"}]`,
			wantDrift: true,
		},
		{
			name: "unexpected binding",
			bindings: `"80/tcp":[{"HostIp":"","HostPort":"8080"},{"HostIp":"","HostPort":"32768"}],
				"53/udp":[{"HostIp":"","HostPort":"32769"},{"HostIp":"","HostPort":"32770"}]`,
			wantDrift: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pod := podman.PodInspection{JSON: []byte(`{"InfraConfig":{"PortBindings":{` + tt.bindings + `}}}`)}
			err := verifyPodPorts(pod, configured)
			if tt.wantDrift {
				if err == nil || !strings.Contains(err.Error(), "pod ports differs from the configuration") {
					t.Fatalf("verifyPodPorts() = %v, want port drift", err)
				}
			} else if err != nil {
				t.Fatalf("verifyPodPorts() = %v, want success", err)
			}
		})
	}
}
