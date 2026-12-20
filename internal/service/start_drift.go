package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/podman"
)

type configurationDrift string

func (d configurationDrift) Error() string {
	return string(d) + " differs from the configuration; explicitly remove and recreate the resource"
}

func drift(setting string) error { return configurationDrift(setting) }

func unverifiable(setting string) error {
	return fmt.Errorf("could not verify %s from Podman inspection", setting)
}

func reportUnverified(stderr io.Writer, target string, err error) error {
	var mismatch configurationDrift
	if errors.As(err, &mismatch) {
		return fmt.Errorf("%s: %w", target, err)
	}
	if stderr != nil {
		fmt.Fprintf(stderr, "Warning: %s: %v\n", target, err)
	}
	return nil
}

type publishKey struct {
	containerPort, protocol, hostIP string
}

func verifyPodPorts(pod podman.PodInspection, configured []string) error {
	ports, err := pod.PublishedPorts()
	if err != nil {
		return err
	}
	observed := make(map[publishKey]map[int]int)
	for portKey, bindings := range ports {
		port, protocol, ok := strings.Cut(portKey, "/")
		if _, err := strconv.ParseUint(port, 10, 16); err != nil || !ok ||
			(protocol != "tcp" && protocol != "udp" && protocol != "sctp") || len(bindings) == 0 {
			return unverifiable("pod ports")
		}
		for _, binding := range bindings {
			hostPort, err := strconv.ParseUint(binding.HostPort, 10, 16)
			if err != nil || hostPort == 0 || binding.HostIP == nil {
				return unverifiable("pod ports")
			}
			hostIP, valid := publishAddress(*binding.HostIP)
			if !valid {
				return unverifiable("pod ports")
			}
			key := publishKey{containerPort: port, protocol: protocol, hostIP: hostIP}
			if observed[key] == nil {
				observed[key] = make(map[int]int)
			}
			observed[key][int(hostPort)]++
		}
	}
	// Match fixed host ports first. Any remaining bindings must account for
	// the configured ports whose host port is assigned by Podman.
	automatic := make(map[publishKey]int)
	for _, value := range configured {
		mapping, err := config.ParsePublishedPort(value)
		if err != nil {
			return unverifiable("pod ports")
		}
		ip, _ := publishAddress(mapping.HostIP)
		for port := mapping.ContainerFirst; port <= mapping.ContainerLast; port++ {
			key := publishKey{containerPort: strconv.Itoa(port), protocol: mapping.Protocol, hostIP: ip}
			if mapping.HostFirst == 0 {
				automatic[key]++
				continue
			}
			hostPort := mapping.HostFirst + port - mapping.ContainerFirst
			if observed[key][hostPort] == 0 {
				return drift("pod ports")
			}
			observed[key][hostPort]--
		}
	}
	for key, bindings := range observed {
		count := 0
		for _, remaining := range bindings {
			count += remaining
		}
		if count != automatic[key] {
			return drift("pod ports")
		}
		delete(automatic, key)
	}
	if len(automatic) > 0 {
		return drift("pod ports")
	}
	return nil
}

func publishAddress(value string) (string, bool) {
	if value == "" || value == "0.0.0.0" {
		return "", true
	}
	addr, err := netip.ParseAddr(value)
	if err != nil {
		return "", false
	}
	return addr.String(), true
}

// Podman 4.3.1 retains the original argv, including the separator and image
// spelling. Recognize the create form emitted by APC. Other forms can still
// supply effective settings through the structured inspection fields.
func recordedService(container podman.StartSettings) (config.Container, bool) {
	args := container.Config.CreateCommand
	start := slices.Index(args, "create")
	if start < 0 {
		return config.Container{}, false
	}
	args = args[start+1:]
	var recorded config.Container
	for len(args) >= 2 {
		flag, value := args[0], args[1]
		switch flag {
		case "--":
			recorded.Image = value
			recorded.Command = args[2:]
			return recorded, value != ""
		case "--pull=never":
			args = args[1:]
			continue
		case "--name", "--pod", "--label":
			// Identity, labels, and pod membership are checked separately.
		case "--env":
			recorded.Environment = append(recorded.Environment, value)
		case "--volume":
			recorded.Volumes = append(recorded.Volumes, value)
		default:
			return config.Container{}, false
		}
		args = args[2:]
	}
	return config.Container{}, false
}

type imageCommandInspector interface {
	ImageCommand(context.Context, string) ([]string, error)
}

func verifyServiceSettings(ctx context.Context, adapter imageCommandInspector, container podman.StartSettings, desired config.Container) error {
	recorded, ok := recordedService(container)
	var imageErr error
	if !ok {
		imageErr = unverifiable("service image reference")
	} else if recorded.Image != desired.Image {
		imageErr = drift("service image reference")
	}

	return errors.Join(
		imageErr,
		verifyServiceCommand(ctx, adapter, container, recorded.Command, desired.Command, ok),
		verifyEnvironment(container.Config.Environment, recorded.Environment, desired.Environment, ok),
		verifyMounts(container.Mounts, recorded.Volumes, desired.Volumes, ok),
	)
}

func verifyServiceCommand(ctx context.Context, adapter imageCommandInspector, container podman.StartSettings, recorded, desired []string, recordedOK bool) error {
	if len(desired) == 0 && !recordedOK {
		return unverifiable("service command with the original image default")
	}
	var actual []string
	if err := json.Unmarshal(container.Config.Command, &actual); err != nil {
		return unverifiable("service command")
	}
	expected := desired
	if len(expected) == 0 && len(recorded) != 0 {
		var err error
		expected, err = adapter.ImageCommand(ctx, container.ImageID)
		if err != nil {
			return unverifiable("service command with the original image default")
		}
	}
	if (len(desired) != 0 || len(recorded) != 0) && !slices.Equal(actual, expected) {
		return drift("service command")
	}
	return nil
}

type environmentObservation struct {
	values     map[string]string
	unresolved []string
}

func literalEnvironment(entries []string) environmentObservation {
	env := environmentObservation{values: make(map[string]string)}
	for _, entry := range entries {
		key, value, ok := strings.Cut(entry, "=")
		key = strings.TrimLeft(key, " \t")
		if ok && key != "" {
			env.values[key] = value
			continue
		}
		if key == "" {
			key = "*"
		}
		env.unresolved = append(env.unresolved, key)
		// Podman processes entries in order. A later host-derived entry
		// can override earlier assignments to matching names.
		maps.DeleteFunc(env.values, func(name, _ string) bool { return hostEnvironmentMatches(key, name) })
	}
	return env
}

func hostEnvironmentMatches(entry, name string) bool {
	if prefix, wildcard := strings.CutSuffix(entry, "*"); wildcard {
		return strings.HasPrefix(name, prefix)
	}
	return entry == name
}

func environmentDiffers(expected, actual environmentObservation) bool {
	for key, value := range expected.values {
		if got, found := actual.values[key]; found {
			if got != value {
				return true
			}
		} else if !slices.ContainsFunc(actual.unresolved, func(entry string) bool { return hostEnvironmentMatches(entry, key) }) {
			return true
		}
	}
	return false
}

func verifyEnvironment(observed *[]string, recorded, desired []string, recordedOK bool) error {
	after := literalEnvironment(desired)
	var before environmentObservation
	if recordedOK {
		before = literalEnvironment(recorded)
		if environmentDiffers(after, before) || environmentDiffers(before, after) {
			return drift("service environment")
		}
	}
	if observed == nil {
		return unverifiable("service environment")
	}
	effective := literalEnvironment(*observed)
	if environmentDiffers(after, effective) {
		return drift("service environment")
	}
	if len(after.unresolved)+len(before.unresolved)+len(effective.unresolved) > 0 {
		return unverifiable("service environment (non-literal entries)")
	}
	if !recordedOK {
		return unverifiable("additional service environment overrides")
	}
	return nil
}

type serviceVolume struct {
	source, destination, options string
}

func splitVolume(value string) serviceVolume {
	prefix := filepath.VolumeName(value)
	first, rest, ok := strings.Cut(value[len(prefix):], ":")
	if !ok {
		return serviceVolume{destination: value}
	}
	destination, options, _ := strings.Cut(rest, ":")
	return serviceVolume{prefix + first, destination, options}
}

func (v serviceVolume) bind() bool {
	return strings.HasPrefix(v.source, "/") || filepath.IsAbs(v.source)
}

func volumeSet(values []string) (map[string]serviceVolume, bool) {
	result := make(map[string]serviceVolume)
	for _, value := range values {
		volume := splitVolume(value)
		if _, found := result[volume.destination]; found {
			return nil, false
		}
		options := strings.FieldsFunc(volume.options, func(r rune) bool { return r == ',' })
		options = slices.DeleteFunc(options, func(value string) bool { return value == "rw" })
		slices.Sort(options)
		volume.options = strings.Join(options, ",")
		result[volume.destination] = volume
	}
	return result, true
}

func verifyMounts(observed []podman.ContainerMount, recorded, desired []string, recordedOK bool) error {
	after, afterOK := volumeSet(desired)
	if !afterOK {
		return unverifiable("service mounts with repeated destinations")
	}
	var findings []error
	if recordedOK {
		before, beforeOK := volumeSet(recorded)
		switch {
		case !beforeOK:
			findings = append(findings, unverifiable("recorded service mounts with repeated destinations"))
		case !maps.EqualFunc(before, after, recordedMountMatches):
			return drift("service mounts")
		}
	}
	complete := observed != nil && !slices.ContainsFunc(observed, func(m podman.ContainerMount) bool { return m.Destination == "" })
	var missingEvidence bool
	for _, destination := range slices.Sorted(maps.Keys(after)) {
		index := slices.IndexFunc(observed, func(m podman.ContainerMount) bool { return m.Destination == destination })
		switch {
		case index >= 0:
			findings = append(findings, verifyMount(observed[index], after[destination]))
		case complete:
			return drift("service mounts")
		default:
			missingEvidence = true
		}
	}
	if missingEvidence {
		findings = append(findings, unverifiable("service mounts"))
	}
	if !recordedOK {
		findings = append(findings, unverifiable("additional service mounts"))
	}
	return errors.Join(findings...)
}

func recordedMountMatches(recorded, desired serviceVolume) bool {
	if desired.bind() && strings.HasPrefix(recorded.source, ".") {
		// Podman resolves relative bind sources from its working directory.
		// The effective mount supplies the source for this comparison.
		recorded.source = desired.source
	}
	return recorded == desired
}

func verifyMount(mount podman.ContainerMount, volume serviceVolume) error {
	var findings []error
	kind, source := "volume", mount.Name
	if volume.bind() {
		kind, source = "bind", mount.Source
	}
	switch {
	case mount.Type != "" && mount.Type != kind:
		return drift("service " + kind + " mounts")
	case mount.Type == "" || source == "":
		findings = append(findings, unverifiable("service "+kind+" mounts"))
	case volume.source != "" && source != volume.source:
		return drift("service " + kind + " mounts")
	}
	options := strings.Split(volume.options, ",")
	expectedRW := !slices.Contains(options, "ro")
	switch {
	case mount.RW == nil:
		findings = append(findings, unverifiable("service mount access"))
	case *mount.RW != expectedRW:
		return drift("service mount access")
	}
	for _, option := range options {
		switch option {
		case "", "ro":
		case "z", "Z":
			if mount.Mode != option {
				findings = append(findings, unverifiable("service mount relabel option"))
			}
		case "shared", "rshared", "slave", "rslave", "private", "rprivate", "unbindable", "runbindable":
			if mount.Propagation != option {
				findings = append(findings, unverifiable("service mount propagation"))
			}
		default:
			if !slices.Contains(mount.Options, option) {
				findings = append(findings, unverifiable("service mount option"))
			}
		}
	}
	return errors.Join(findings...)
}
