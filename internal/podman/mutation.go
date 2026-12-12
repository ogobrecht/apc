package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

type mutationBackend struct {
	Host struct {
		Hostname        string
		ServiceIsRemote *bool
		RemoteSocket    struct{ Path string }
		Security        struct{ Rootless *bool }
	}
	Store struct{ GraphRoot, RunRoot string }
}

// mutateService is shared by filtered Service mutations. The caller supplies
// the inspection already checked against the project's ownership and membership.
func (cli CLI) mutateService(ctx context.Context, target ContainerInspection, operation, action string, flags ...string) ([]byte, error) {
	if !fullID.MatchString(target.ID) {
		return nil, fmt.Errorf("%s: could not verify container ID", action)
	}
	var backend mutationBackend
	if err := cli.readMutationJSON(ctx, &backend, "inspect selected backend", "info", "--format", "json"); err != nil {
		return nil, err
	}
	if backend.Host.ServiceIsRemote == nil {
		return nil, errors.New("could not verify whether the selected Podman backend is remote")
	}
	args := []string{"--remote=false", "container", operation, "--filter", "id=^" + target.ID + "$"}
	args = append(args, flags...)
	if *backend.Host.ServiceIsRemote {
		var err error
		args, err = cli.guestMutationArgs(ctx, backend, target, args)
		if err != nil {
			return nil, err
		}
	}
	return cli.runServiceMutation(ctx, action, args...)
}

func (cli CLI) readMutationJSON(ctx context.Context, result any, action string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, inspectionTimeout)
	defer cancel()
	output, err := cli.newCommand(ctx, args...).Output()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	// Connection and store details can appear in both command output streams.
	if err != nil {
		return fmt.Errorf("podman: %s: %w", action, err)
	}
	if err := json.Unmarshal(output, result); err != nil {
		return fmt.Errorf("podman: could not decode response to %s", action)
	}
	return nil
}

func (cli CLI) selectedMutationURI(ctx context.Context) (string, error) {
	name := os.Getenv("CONTAINER_CONNECTION")
	if host := os.Getenv("CONTAINER_HOST"); name == "" && host != "" {
		return host, nil
	}
	var connections []struct {
		Name, URI string
		Default   bool
	}
	if err := cli.readMutationJSON(ctx, &connections, "list connections", "system", "connection", "list", "--format", "json"); err != nil {
		return "", err
	}
	var uri string
	matches := 0
	for _, connection := range connections {
		if (name != "" && name == connection.Name) || (name == "" && connection.Default) {
			matches++
			uri = connection.URI
		}
	}
	if matches != 1 || uri == "" {
		return "", errors.New("could not identify exactly one selected Podman connection")
	}
	return uri, nil
}

var rootlessSocket = regexp.MustCompile(`^/run/user/([1-9][0-9]*)/podman/podman\.sock$`)

func (backend mutationBackend) guestUID(endpoint *url.URL) (string, error) {
	rootless := backend.Host.Security.Rootless
	socket := strings.TrimPrefix(backend.Host.RemoteSocket.Path, "unix://")
	if rootless != nil && socket == endpoint.Path {
		user := endpoint.User.Username()
		if *rootless && user != "root" {
			if match := rootlessSocket.FindStringSubmatch(socket); match != nil {
				return match[1], nil
			}
		}
		if !*rootless && user == "root" && socket == "/run/podman/podman.sock" {
			return "0", nil
		}
	}
	return "", errors.New("could not verify the selected Podman machine account and socket")
}

func (cli CLI) guestMutationArgs(ctx context.Context, backend mutationBackend, target ContainerInspection, args []string) ([]string, error) {
	uri, err := cli.selectedMutationURI(ctx)
	if err != nil {
		return nil, err
	}
	endpoint, err := url.Parse(uri)
	if err != nil || endpoint.Scheme != "ssh" || !sshUser.MatchString(endpoint.User.Username()) ||
		endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, errors.New("selected Podman connection must use a local machine SSH endpoint")
	}
	switch endpoint.Hostname() {
	case "localhost", "127.0.0.1", "::1":
	default:
		return nil, errors.New("selected Podman connection must use a local machine SSH endpoint")
	}
	port, err := strconv.ParseUint(endpoint.Port(), 10, 16)
	if err != nil || port == 0 {
		return nil, errors.New("could not verify the selected Podman machine SSH port")
	}
	uid, err := backend.guestUID(endpoint)
	if err != nil {
		return nil, err
	}
	user := endpoint.User.Username()
	machine, err := cli.runningMachine(ctx, int(port), user)
	if err != nil {
		return nil, err
	}
	if backend.Host.Hostname == "" || backend.Store.GraphRoot == "" || backend.Store.RunRoot == "" {
		return nil, errors.New("could not verify the selected Podman store")
	}
	labels := target.Config.Labels
	if !fullID.MatchString(target.PodID) || target.Name == "" || labels["managed_by"] != "apc" ||
		labels["apc.role"] != "service" || labels["apc.project_id"] == "" || labels["apc.name"] == "" {
		return nil, errors.New("could not verify the selected Service ownership for guest mutation")
	}
	store := fmt.Sprintf(storeFields, backend.Host.Hostname, backend.Store.GraphRoot, backend.Store.RunRoot, *backend.Host.Security.Rootless)
	identity := fmt.Sprintf(serviceFields, target.ID, target.Name, target.PodID,
		labels["managed_by"], labels["apc.project_id"], labels["apc.role"], labels["apc.name"])
	command := guestShellCommand(append([]string{"sh", "-c", verifyGuestMutation, "apc", user, uid,
		store, identity, target.ID, storeFormat, serviceFormat}, args...)...)
	return []string{"machine", "ssh", "--username", user, "--", machine, command}, nil
}

func (cli CLI) runningMachine(ctx context.Context, port int, user string) (string, error) {
	var machines []struct {
		Name, RemoteUsername string
		Port                 int
		Running              bool
	}
	if err := cli.readMutationJSON(ctx, &machines, "list machines", "machine", "list", "--format", "json"); err != nil {
		return "", err
	}
	var name string
	matches := 0
	for _, machine := range machines {
		// Podman registers a root SSH connection as well as the configured user.
		if machine.Running && machine.Port == port && (user == machine.RemoteUsername || user == "root") {
			name = machine.Name
			matches++
		}
	}
	if matches == 1 && name != "" {
		names := 0
		for _, machine := range machines {
			if machine.Name == name {
				names++
			}
		}
		if names == 1 {
			return name, nil
		}
	}
	return "", errors.New("could not match the selected Podman SSH endpoint and user to exactly one running machine")
}

var sshUser = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*\$?$`)

const storeFields = "%q %q %q %t"
const storeFormat = `{{printf "` + storeFields + `" .Host.Hostname .Store.GraphRoot .Store.RunRoot .Host.Security.Rootless}}`
const serviceFields = "%q %q %q %q %q %q %q"
const serviceFormat = `{{printf "` + serviceFields + `" .ID .Name .Pod (index .Config.Labels "managed_by") (index .Config.Labels "apc.project_id") (index .Config.Labels "apc.role") (index .Config.Labels "apc.name")}}`

// Check and mutate within one SSH session so the guest cannot change between
// the checks and the mutation. The filter still handles the container vanishing.
const verifyGuestMutation = `
fail() { printf 'apc: could not verify guest %s\n' "$1" >&2; exit 125; }
[ "$(id -un)" = "$1" ] && [ "$(id -u)" = "$2" ] || fail account
store=$(podman --remote=false info --format "$6") && [ "$store" = "$3" ] || fail store
service=$(podman --remote=false container inspect --format "$7" -- "$5") && [ "$service" = "$4" ] || fail service
shift 7
exec podman "$@"
`

// Podman hands the command to SSH for interpretation by the guest shell.
func guestShellCommand(args ...string) string {
	for i, arg := range args {
		args[i] = "'" + strings.ReplaceAll(arg, "'", `'"'"'`) + "'"
	}
	return strings.Join(args, " ")
}
