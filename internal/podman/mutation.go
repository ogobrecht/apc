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

type backendInfo struct {
	Host struct {
		Hostname        string
		ServiceIsRemote *bool
		RemoteSocket    struct{ Path string }
		Security        struct{ Rootless *bool }
	}
	Store struct{ GraphRoot, RunRoot string }
}

func (cli CLI) inspectBackend(ctx context.Context) (backendInfo, error) {
	var backend backendInfo
	err := cli.readBackendJSON(ctx, &backend, "inspect selected backend", "info", "--format", "json")
	return backend, err
}

func (backend backendInfo) storeIdentity() string {
	return fmt.Sprintf(storeFields, backend.Host.Hostname, backend.Store.GraphRoot, backend.Store.RunRoot, *backend.Host.Security.Rootless)
}

// StopContainer stops only the verified Service container.
func (cli CLI) StopContainer(ctx context.Context, target ContainerInspection) error {
	return cli.mutateService(ctx, target, "stop", "stopping")
}

// RestartContainer restarts only the verified Service container, starting it if stopped.
func (cli CLI) RestartContainer(ctx context.Context, target ContainerInspection) error {
	return cli.mutateService(ctx, target, "restart", "restarting")
}

// RemoveContainer removes only the verified Service container, including when running.
func (cli CLI) RemoveContainer(ctx context.Context, target ContainerInspection) error {
	return cli.mutateService(ctx, target, "rm", "removing", "--force")
}

// mutateService requires an inspection already checked for project ownership
// and pod membership.
func (cli CLI) mutateService(ctx context.Context, target ContainerInspection, operation, activity string, options ...string) error {
	action := operation + " container"
	args, err := cli.engineMutationArgs(ctx, target, operation, options...)
	if err != nil {
		return err
	}
	output, err := cli.runMutation(ctx, action, args...)
	if err != nil {
		return err
	}
	// Podman can report success with empty output when the filter selects nothing.
	if strings.TrimSpace(string(output)) != target.ID {
		return fmt.Errorf("%s: Podman did not report %s the verified container ID (the container may have disappeared)", action, activity)
	}
	return nil
}

func (cli CLI) engineMutationArgs(ctx context.Context, target ContainerInspection, operation string, options ...string) ([]string, error) {
	if !target.HasFullID() {
		return nil, fmt.Errorf("%s container: could not verify container ID", operation)
	}
	backend, err := cli.inspectBackend(ctx)
	if err != nil {
		return nil, err
	}
	if backend.Host.ServiceIsRemote == nil {
		return nil, errors.New("could not verify whether the selected Podman backend is remote")
	}
	args := append([]string{"--remote=false", "container", operation, "--filter", exactIDFilter(target.ID)}, options...)
	if !*backend.Host.ServiceIsRemote {
		return args, nil
	}
	return cli.guestMutationArgs(ctx, backend, target, args)
}

func exactIDFilter(id string) string { return "id=^" + id + "$" }

func (cli CLI) readBackendJSON(ctx context.Context, result any, action string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, inspectionTimeout)
	defer cancel()
	output, err := cli.newCommand(ctx, args...).Output()
	if contextErr := ctx.Err(); contextErr != nil {
		err = contextErr
	}
	// Omit command output because either stream can contain connection and store details.
	if err != nil {
		return fmt.Errorf("podman: %s: %w", action, err)
	}
	if err := json.Unmarshal(output, result); err != nil {
		return fmt.Errorf("podman: could not decode response to %s", action)
	}
	return nil
}

func (cli CLI) selectedConnectionURI(ctx context.Context) (string, error) {
	connectionName := os.Getenv("CONTAINER_CONNECTION")
	if host := os.Getenv("CONTAINER_HOST"); connectionName == "" && host != "" {
		return host, nil
	}
	var connections []struct {
		Name, URI string
		Default   bool
	}
	if err := cli.readBackendJSON(ctx, &connections, "list connections", "system", "connection", "list", "--format", "json"); err != nil {
		return "", err
	}
	var uri string
	matches := 0
	for _, connection := range connections {
		selected := connection.Default
		if connectionName != "" {
			selected = connection.Name == connectionName
		}
		if selected {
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

func (backend backendInfo) guestUID(user, endpointPath string) (string, error) {
	rootless := backend.Host.Security.Rootless
	socket := strings.TrimPrefix(backend.Host.RemoteSocket.Path, "unix://")
	accountErr := errors.New("could not verify the selected Podman machine account and socket")
	if rootless == nil || socket != endpointPath {
		return "", accountErr
	}
	switch {
	case *rootless && user != "root":
		if match := rootlessSocket.FindStringSubmatch(socket); match != nil {
			return match[1], nil
		}
	case !*rootless && user == "root" && socket == "/run/podman/podman.sock":
		return "0", nil
	}
	return "", accountErr
}

type selectedMachine struct {
	name, user, uid string
	socket          string
}

func (cli CLI) selectedMachine(ctx context.Context, backend backendInfo) (selectedMachine, error) {
	uri, err := cli.selectedConnectionURI(ctx)
	if err != nil {
		return selectedMachine{}, err
	}
	endpoint, err := url.Parse(uri)
	if err != nil || endpoint.Scheme != "ssh" || !sshUser.MatchString(endpoint.User.Username()) ||
		endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return selectedMachine{}, errors.New("selected Podman connection must use a local machine SSH endpoint")
	}
	switch endpoint.Hostname() {
	case "localhost", "127.0.0.1", "::1":
	default:
		return selectedMachine{}, errors.New("selected Podman connection must use a local machine SSH endpoint")
	}
	port, err := strconv.ParseUint(endpoint.Port(), 10, 16)
	if err != nil || port == 0 {
		return selectedMachine{}, errors.New("could not verify the selected Podman machine SSH port")
	}
	user := endpoint.User.Username()
	uid, err := backend.guestUID(user, endpoint.Path)
	if err != nil {
		return selectedMachine{}, err
	}
	machine, err := cli.runningMachine(ctx, int(port), user)
	if err != nil {
		return selectedMachine{}, err
	}
	return selectedMachine{name: machine, user: user, uid: uid, socket: endpoint.Path}, nil
}

func (cli CLI) guestMutationArgs(ctx context.Context, backend backendInfo, target ContainerInspection, args []string) ([]string, error) {
	machine, err := cli.selectedMachine(ctx, backend)
	if err != nil {
		return nil, err
	}
	if backend.Host.Hostname == "" || backend.Store.GraphRoot == "" || backend.Store.RunRoot == "" {
		return nil, errors.New("could not verify the selected Podman store")
	}
	labels := target.Config.Labels
	role := labels["apc.role"]
	if !IsFullID(target.PodID) || target.Name == "" || labels["managed_by"] != "apc" ||
		(role != "service" && role != "client") || labels["apc.project_id"] == "" || labels["apc.name"] == "" {
		return nil, errors.New("could not verify the selected container ownership for guest mutation")
	}
	format := serviceFormat
	identity := fmt.Sprintf(mutationIdentityFormat, target.ID, target.Name, target.PodID,
		labels["managed_by"], labels["apc.project_id"], role, labels["apc.name"])
	if role == "client" {
		token := labels[ClientInvocationLabel]
		if !clientToken.MatchString(token) {
			return nil, errors.New("could not verify the selected Client invocation for guest mutation")
		}
		format = clientMutationFormat
		identity += fmt.Sprintf(" %q", token)
	}
	shellArgs := []string{"sh", "-c", verifyGuestMutation, "apc", machine.user, machine.uid,
		backend.storeIdentity(), identity, target.ID, storeFormat, format}
	command := guestShellCommand(append(shellArgs, args...)...)
	return []string{"machine", "ssh", "--username", machine.user, "--", machine.name, command}, nil
}

func (cli CLI) runningMachine(ctx context.Context, port int, user string) (string, error) {
	var machines []struct {
		Name, RemoteUsername string
		Port                 int
		Running              bool
	}
	if err := cli.readBackendJSON(ctx, &machines, "list machines", "machine", "list", "--format", "json"); err != nil {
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
	matchErr := errors.New("could not match the selected Podman SSH endpoint and user to exactly one running machine")
	if matches != 1 || name == "" {
		return "", matchErr
	}
	// SSH selects by name, so even a stopped machine with the same name is ambiguous.
	names := 0
	for _, machine := range machines {
		if machine.Name == name {
			names++
		}
	}
	if names != 1 {
		return "", matchErr
	}
	return name, nil
}

var sshUser = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*\$?$`)

const storeFields = "%q %q %q %t"
const storeFormat = `{{printf "` + storeFields + `" .Host.Hostname .Store.GraphRoot .Store.RunRoot .Host.Security.Rootless}}`
const mutationIdentityFormat = "%q %q %q %q %q %q %q"
const mutationFields = `.ID .Name .Pod ` +
	`(index .Config.Labels "managed_by") (index .Config.Labels "apc.project_id") ` +
	`(index .Config.Labels "apc.role") (index .Config.Labels "apc.name")`
const serviceFormat = `{{printf "` + mutationIdentityFormat + `" ` + mutationFields + `}}`
const clientMutationFormat = `{{printf "` + mutationIdentityFormat + ` %q" ` + mutationFields +
	` (index .Config.Labels "` + ClientInvocationLabel + `")}}`

// Verify and mutate over the same SSH connection. The full-ID filter handles a
// container that disappears after inspection.
const verifyGuestMutation = `
fail() { printf 'apc: could not verify guest %s\n' "$1" >&2; exit 125; }
expected_user=$1
expected_uid=$2
expected_store=$3
expected_container=$4
container_id=$5
store_format=$6
container_format=$7
shift 7

[ "$(id -un)" = "$expected_user" ] && [ "$(id -u)" = "$expected_uid" ] || fail account
store=$(podman --remote=false info --format "$store_format") && [ "$store" = "$expected_store" ] || fail store
container=$(podman --remote=false container inspect --format "$container_format" -- "$container_id") && [ "$container" = "$expected_container" ] || fail container
exec podman "$@"
`

// Podman hands the command to SSH for interpretation by the guest shell.
func guestShellCommand(args ...string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = "'" + strings.ReplaceAll(arg, "'", `'"'"'`) + "'"
	}
	return strings.Join(quoted, " ")
}
