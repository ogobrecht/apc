package config

import (
	"fmt"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/ogobrecht/apc/internal/names"
)

var (
	fieldName     = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	containerName = regexp.MustCompile(`^[a-z]+[a-z0-9]*$`)
	commandName   = regexp.MustCompile(`^[a-z0-9]+[a-z0-9_-]+$`)
	volumeName    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	dnsLabel      = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	urlScheme     = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
	drivePath     = regexp.MustCompile(`^[a-zA-Z]:[\\/]`)
)

func sortedKeys[V any](table map[string]V) []string {
	return slices.Sorted(maps.Keys(table))
}

func (p *Project) validate(reserved []string) error {
	if p.Version != 1 {
		return fmt.Errorf("version: must be 1")
	}
	if !names.MatchesProjectNamePattern(p.Pod.Name) || p.Pod.Name == "infra" {
		return fmt.Errorf("pod.name: must match [a-z0-9_-]+ and must differ from infra")
	}
	for _, label := range []string{"managed_by", "apc.project_id", "apc.role", "apc.name"} {
		if _, exists := p.Pod.Labels[label]; exists {
			return fmt.Errorf("%s: reserved label", childPath("pod.labels", label))
		}
	}
	if len(p.Services) == 0 {
		return fmt.Errorf("services: at least one service is required")
	}
	hostPorts := make(map[int]string)
	if err := p.validateContainers("services", p.Services, hostPorts); err != nil {
		return err
	}
	if err := p.validateContainers("clients", p.Clients, hostPorts); err != nil {
		return err
	}
	return p.validateCommands(reserved)
}

func (p *Project) validateContainers(section string, containers map[string]Container, hostPorts map[int]string) error {
	for _, name := range sortedKeys(containers) {
		field := childPath(section, name)
		if len(name) > 60 || !containerName.MatchString(name) || name == "infra" {
			return fmt.Errorf("%s: name must match [a-z]+[a-z0-9]*, have at most 60 characters, and differ from infra", field)
		}
		container := containers[name]
		for i, port := range container.Ports {
			portField := fmt.Sprintf("%s.ports[%d]", field, i)
			mapping, err := ParsePublishedPort(port)
			if err != nil {
				return fmt.Errorf("%s: %w", portField, err)
			}
			if mapping.HostFirst == 0 {
				continue // Podman assigns the host port.
			}
			for hostPort := mapping.HostFirst; hostPort <= mapping.HostLast; hostPort++ {
				if previous, exists := hostPorts[hostPort]; exists {
					return fmt.Errorf("%s: host port overlaps %s", portField, previous)
				}
				hostPorts[hostPort] = portField
			}
		}
		for i, volume := range container.Volumes {
			resolved, err := resolveVolume(p.Directory, volume)
			if err != nil {
				return fmt.Errorf("%s.volumes[%d]: %w", field, i, err)
			}
			container.Volumes[i] = resolved
		}
	}
	return nil
}

func (p *Project) validateCommands(reserved []string) error {
	seen := make(map[string]string, len(p.Commands))
	for i, command := range p.Commands {
		field := fmt.Sprintf("commands[%d]", i)
		nameField := field + ".name"
		if !commandName.MatchString(command.Name) {
			return fmt.Errorf("%s: must match %s", nameField, commandName)
		}
		if slices.Contains(reserved, command.Name) {
			return fmt.Errorf("%s: reserved command name", nameField)
		}
		if previous, exists := seen[command.Name]; exists {
			return fmt.Errorf("%s: duplicate command name also defined at %s", nameField, previous)
		}
		seen[command.Name] = nameField
		if len(command.Command) == 0 || command.Command[0] == "" {
			return fmt.Errorf("%s.command: a nonempty first entry is required", field)
		}
		if err := validateCommandArguments(field, command.Arguments); err != nil {
			return err
		}
		if command.Service != nil && command.Client != nil {
			return fmt.Errorf("%s: choose at most one of service and client", field)
		}
		if command.Service != nil {
			if _, exists := p.Services[*command.Service]; !exists {
				return fmt.Errorf("%s.service: must reference a configured service", field)
			}
		}
		if command.Client != nil {
			if _, exists := p.Clients[*command.Client]; !exists {
				return fmt.Errorf("%s.client: must reference a configured client", field)
			}
		}
	}
	return nil
}

func validateCommandArguments(field string, arguments []string) error {
	seenOptional := false
	for i, label := range arguments {
		required := strings.HasPrefix(label, "<") && strings.HasSuffix(label, ">")
		optional := isOptionalArgumentLabel(label)
		if (!required && !optional) || strings.TrimSpace(label[1:len(label)-1]) == "" ||
			strings.ContainsFunc(label, func(r rune) bool { return !unicode.IsGraphic(r) }) {
			return fmt.Errorf("%s.arguments[%d]: expected a nonblank, single-line <required label> or [optional label]", field, i)
		}
		if required && seenOptional {
			return fmt.Errorf("%s.arguments[%d]: required arguments must precede optional arguments", field, i)
		}
		seenOptional = optional
	}
	return nil
}

func isOptionalArgumentLabel(label string) bool {
	return strings.HasPrefix(label, "[") && strings.HasSuffix(label, "]")
}

// PublishedPort holds the validated addresses and ranges for one publish argument.
type PublishedPort struct {
	HostIP, Protocol              string
	HostFirst, HostLast           int
	ContainerFirst, ContainerLast int
}

// ParsePublishedPort parses a Podman publish argument. A zero host port means
// the backend assigns one.
func ParsePublishedPort(mapping string) (PublishedPort, error) {
	address, protocol, hasProtocol := strings.Cut(mapping, "/")
	protocol = strings.ToLower(protocol)
	if !hasProtocol {
		protocol = "tcp"
	}
	if protocol != "tcp" && protocol != "udp" && protocol != "sctp" {
		return PublishedPort{}, fmt.Errorf("port protocol must be tcp, udp, or sctp")
	}
	host, container := "", address
	if colon := strings.LastIndexByte(address, ':'); colon >= 0 {
		host, container = address[:colon], address[colon+1:]
	}
	containerFirst, containerLast, ok := parsePortRange(container)
	if !ok || containerFirst == 0 {
		return PublishedPort{}, fmt.Errorf("expected a container port or range from 1 to 65535")
	}
	port := PublishedPort{Protocol: protocol, ContainerFirst: containerFirst, ContainerLast: containerLast}
	if strings.Contains(host, ":") {
		ip, hostPort, err := net.SplitHostPort(host)
		if err != nil {
			return PublishedPort{}, fmt.Errorf("invalid host IP or port syntax")
		}
		if net.ParseIP(ip) == nil {
			return PublishedPort{}, fmt.Errorf("expected a host IP address")
		}
		port.HostIP, host = ip, hostPort
	}
	if host == "" {
		return port, nil
	}
	first, last, ok := parsePortRange(host)
	if !ok || first == 0 {
		return PublishedPort{}, fmt.Errorf("expected a host port or range from 1 to 65535")
	}
	if last-first != containerLast-containerFirst {
		return PublishedPort{}, fmt.Errorf("host and container port ranges must have the same size")
	}
	port.HostFirst, port.HostLast = first, last
	return port, nil
}

func parsePortRange(value string) (int, int, bool) {
	start, end, rangeGiven := strings.Cut(value, "-")
	first, err := strconv.ParseUint(start, 10, 16)
	if err != nil {
		return 0, 0, false
	}
	if !rangeGiven {
		return int(first), int(first), true
	}
	last, err := strconv.ParseUint(end, 10, 16)
	return int(first), int(last), err == nil && first < last
}

func resolveVolume(dir, value string) (string, error) {
	if strings.ContainsRune(value, 0) {
		return "", fmt.Errorf("mount contains a NUL character")
	}
	drive := ""
	if drivePath.MatchString(value) {
		drive, value = value[:2], value[2:]
	}
	parts := strings.Split(value, ":")
	dest := parts[0]
	switch {
	case len(parts) > 3:
		return "", fmt.Errorf("expected a mount destination with an optional source and option list")
	case len(parts) >= 2:
		source := drive + parts[0]
		dest = parts[1]
		if len(parts) == 3 && !validMountOptions(parts[2]) {
			return "", fmt.Errorf("invalid mount options")
		}
		switch {
		case filepath.IsAbs(source), strings.HasPrefix(source, "/"):
			parts[0] = source
		case strings.HasPrefix(source, "."):
			parts[0] = absolutePath(dir, source)
		case !volumeName.MatchString(source):
			return "", fmt.Errorf("expected a host path or named volume")
		}
	case drive != "":
		return "", fmt.Errorf("expected a container path after the host path")
	}
	if !strings.HasPrefix(dest, "/") {
		return "", fmt.Errorf("container mount path must be absolute")
	}
	return strings.Join(parts, ":"), nil
}

func validMountOptions(options string) bool {
	seen := make(map[string]bool)
	for option := range strings.SplitSeq(options, ",") {
		group := option
		switch option {
		case "rw", "ro":
			group = "access"
		case "z", "Z", "O":
			group = "label"
		case "copy", "nocopy":
			group = "copy"
		case "dev", "nodev":
			group = "dev"
		case "exec", "noexec":
			group = "exec"
		case "suid", "nosuid":
			group = "suid"
		case "bind", "rbind":
			group = "bind"
		case "shared", "rshared", "slave", "rslave", "private", "rprivate", "unbindable", "runbindable":
			group = "propagation"
		case "U", "idmap", "nocreate", "no-dereference":
		case "cached", "delegated":
			continue
		default:
			key, value, _ := strings.Cut(option, "=")
			if value == "" || (key != "idmap" && key != "upperdir" && key != "workdir") {
				return false
			}
			group = key
		}
		if seen[group] {
			return false
		}
		seen[group] = true
	}
	return true
}

// ResolveDownloadSource classifies an HTTP(S) URL or resolves a local source path.
func ResolveDownloadSource(dir, source string) (string, error) {
	if source == "" || strings.ContainsRune(source, 0) {
		return "", fmt.Errorf("expected a local path or HTTP(S) URL")
	}
	scheme := urlScheme.FindString(source)
	if drivePath.MatchString(source) {
		return source, nil
	}
	if scheme == "" {
		return absolutePath(dir, source), nil
	}
	if !strings.EqualFold(scheme, "http:") && !strings.EqualFold(scheme, "https:") {
		return "", fmt.Errorf("unsupported URL scheme; use HTTP, HTTPS, or a local path")
	}
	u, err := url.Parse(source)
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("expected an HTTP(S) URL with a hostname or IP address")
	}
	if strings.HasPrefix(u.Host, "[") || strings.Contains(u.Hostname(), ":") {
		addr, err := netip.ParseAddr(u.Hostname())
		if err != nil || !addr.Is6() || !strings.HasPrefix(u.Host, "[") {
			return "", fmt.Errorf("expected a bracketed IPv6 address in the URL")
		}
	}
	return source, nil
}

func validSAN(value string) bool {
	if addr, err := netip.ParseAddr(value); err == nil && addr.Zone() == "" {
		return true
	}
	if len(value) > 253 {
		return false
	}
	for label := range strings.SplitSeq(value, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}
