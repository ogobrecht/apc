package config_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/ogobrecht/apc/internal/config"
	"github.com/ogobrecht/apc/internal/projectstate"
	"github.com/pelletier/go-toml/v2"
)

const minimal = "version = 1\n[pod]\nname = 'demo'\n[services.web]\nimage = 'example/web'\n"

func TestDiscovery(t *testing.T) {
	t.Run("one level and ignores symlinks", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "project", "apc.toml")
		writeFile(t, path, minimal)
		writeFile(t, filepath.Join(dir, "other", "nested", "apc.toml"), "{")
		makeLink(t, os.Symlink, path, filepath.Join(dir, "apc.toml"))
		makeLink(t, os.Symlink, filepath.Dir(path), filepath.Join(dir, "linked-project"))
		project, err := config.Load(t.Context(), config.Options{Directory: dir})
		if err != nil {
			t.Fatal(err)
		}
		if project.Path != canonicalPath(t, path) {
			t.Fatalf("loaded %q, want %q", project.Path, path)
		}
		readFile(t, filepath.Join(filepath.Dir(path), ".apc/config.json"))
		assertAbsent(t, filepath.Join(dir, ".apc/config.json"))
	})

	t.Run("all candidates before parsing", func(t *testing.T) {
		dir := t.TempDir()
		for _, path := range []string{"apc.toml", "one/apc.toml", "two/apc.toml"} {
			writeFile(t, filepath.Join(dir, path), "malformed")
		}
		_, err := config.Load(t.Context(), config.Options{Directory: dir})
		checkError(t, err, "discover configuration", "exactly one", filepath.Join("one", "apc.toml"), filepath.Join("two", "apc.toml"))
		assertAbsent(t, filepath.Join(dir, ".apc/config.json"))
	})

	t.Run("no candidate", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "one", "two", "apc.toml"), minimal)
		_, err := config.Load(t.Context(), config.Options{Directory: dir})
		checkError(t, err, "discover configuration", "no apc.toml")
	})

	t.Run("explicit path traverses file and directory symlinks", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "real", "selected.toml")
		writeFile(t, path, minimal)
		writeFile(t, filepath.Join(dir, "apc.toml"), "malformed")
		writeFile(t, filepath.Join(dir, "other", "apc.toml"), "malformed")
		makeLink(t, os.Symlink, path, filepath.Join(dir, "real", "link.toml"))
		makeLink(t, os.Symlink, filepath.Dir(path), filepath.Join(dir, "linked"))
		options := config.Options{Directory: dir, Path: filepath.Join("linked", "link.toml")}
		project, err := config.Load(t.Context(), options)
		if err != nil {
			t.Fatal(err)
		}
		if project.Path != canonicalPath(t, path) || project.Directory != filepath.Dir(project.Path) {
			t.Fatalf("unexpected project location: %q, %q", project.Path, project.Directory)
		}
		readFile(t, filepath.Join(filepath.Dir(path), ".apc/config.json"))
		assertAbsent(t, filepath.Join(dir, ".apc/config.json"))
	})
}

func TestWorkingDirectorySubstitution(t *testing.T) {
	dir := t.TempDir()
	invocation := filepath.Join(dir, "client {{cwd}}")
	if err := os.Mkdir(invocation, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(invocation)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "project", "apc.toml")
	input := minimal + `volumes = ["{{cwd}}:/workdir", "./data:/data"]
[clients.sqlcl]
image = "example/sqlcl"
volumes = ['{{cwd}}:/workdir']
environment = ["PATHS={{cwd}},{{cwd}}"]
[pod.labels]
"{{cwd}}" = "{{cwd}}"
[downloads.archive]
source = "{{cwd}}/input.zip"
target = "output.zip"
extract_to = "{{cwd}}/extracted"
`
	writeFile(t, path, input)

	project, err := config.Load(t.Context(), config.Options{Path: "../project/apc.toml"})
	if err != nil {
		t.Fatal(err)
	}
	serviceMounts := project.Services["web"].Volumes
	wantServiceMounts := []string{cwd + ":/workdir", filepath.Join(project.Directory, "data") + ":/data"}
	if !reflect.DeepEqual(serviceMounts, wantServiceMounts) {
		t.Errorf("service mounts = %q, want %q", serviceMounts, wantServiceMounts)
	}
	client := project.Clients["sqlcl"]
	if client.Volumes[0] != cwd+":/workdir" || client.Environment[0] != "PATHS="+cwd+","+cwd {
		t.Errorf("unexpected client mounts or environment: %q, %q", client.Volumes, client.Environment)
	}
	if project.Pod.Labels["{{cwd}}"] != cwd {
		t.Errorf("unexpected labels: %v", project.Pod.Labels)
	}
	archive := project.Downloads["archive"]
	if archive.Source != filepath.Join(cwd, "input.zip") || archive.ExtractTo == nil || *archive.ExtractTo != filepath.Join(cwd, "extracted") {
		t.Errorf("unexpected archive paths: %+v", archive)
	}
	var exported map[string]any
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(project.Directory, ".apc/config.json"))), &exported); err != nil {
		t.Fatal(err)
	}
	wantEnv := map[string]any{"web": map[string]any{}, "sqlcl": map[string]any{"PATHS": cwd + "," + cwd}}
	if !reflect.DeepEqual(exported["env"], wantEnv) {
		t.Errorf("exported env = %#v, want %#v", exported["env"], wantEnv)
	}
	delete(exported, "env")
	var parsed map[string]any
	if err := toml.Unmarshal([]byte(input), &parsed); err != nil {
		t.Fatal(err)
	}
	wantJSON, err := json.Marshal(parsed)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(wantJSON, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(exported, want) {
		t.Errorf("exported TOML fields = %#v, want %#v", exported, want)
	}
}

func TestEnvironmentReferences(t *testing.T) {
	dir := t.TempDir()
	invocation := filepath.Join(dir, "{{env.web.EMPTY}} {{cwd}}")
	if err := os.Mkdir(invocation, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(invocation)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "apc.toml")
	writeFile(t, path, minimal+`environment = ["FORWARD={{env.ords.PASS}}", "EMPTY=", "MODE=dev", " MODE=prod", "MODE", "APP.MODE=x=y", "CWD={{cwd}}"]
volumes = ["{{env.web.CWD}}:/workdir"]
[pod.labels]
"{{env.web.FORWARD}}" = "{{env.web.FORWARD}}"
[services.ords]
image = "example/ords"
environment = ["PASS={{env.sqlcl.PASS}}"]
[services.empty]
image = "example/empty"
[clients.sqlcl]
image = "example/sqlcl"
environment = ["PASS={{env.web.MODE}}:{{env.web.APP.MODE}}{{env.web.EMPTY}}", "HOST_*"]
[[commands]]
name = 'run-{{env.web.MODE}}'
description = 'Run in {{env.web.MODE}} mode.'
command = ["echo", "{{cwd}}:{{env.web.CWD}}:{{env.web.FORWARD}}:{{env.web.EMPTY}}"]
`)

	project, err := config.Load(t.Context(), config.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	wantEnv := map[string]map[string]string{
		"web":   {"FORWARD": "prod:x=y", "EMPTY": "", "MODE": "prod", "APP.MODE": "x=y", "CWD": cwd},
		"ords":  {"PASS": "prod:x=y"},
		"empty": {},
		"sqlcl": {"PASS": "prod:x=y"},
	}
	wantServiceEntries := []string{"FORWARD=prod:x=y", "EMPTY=", "MODE=dev", " MODE=prod", "MODE", "APP.MODE=x=y", "CWD=" + cwd}
	if got := project.Services["web"].Environment; !reflect.DeepEqual(got, wantServiceEntries) {
		t.Errorf("service environment = %q, want %q", got, wantServiceEntries)
	}
	if got := project.Services["web"].Volumes[0]; got != cwd+":/workdir" {
		t.Errorf("service volume = %q", got)
	}
	if got := project.Clients["sqlcl"].Environment; !reflect.DeepEqual(got, []string{"PASS=prod:x=y", "HOST_*"}) {
		t.Errorf("client environment = %q", got)
	}
	command, ok := project.LookupCommand("run-prod")
	if !ok || command.Description != "Run in prod mode." {
		t.Fatalf("expanded command lookup = %#v, found = %t", command, ok)
	}
	if got := command.Command[1]; got != cwd+":"+cwd+":prod:x=y:" {
		t.Errorf("command argument = %q", got)
	}
	if got := project.Pod.Labels["{{env.web.FORWARD}}"]; got != "prod:x=y" {
		t.Errorf("label value = %q", got)
	}
	var exported struct {
		Env      map[string]map[string]string
		Services map[string]struct{ Environment []string }
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(dir, ".apc/config.json"))), &exported); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(exported.Env, wantEnv) {
		t.Errorf("exported env = %#v, want %#v", exported.Env, wantEnv)
	}
	if got := exported.Services["web"].Environment[0]; got != "FORWARD={{env.ords.PASS}}" {
		t.Errorf("exported environment entry = %q", got)
	}
}

func TestExportPreservesTOMLAndAddsEnvironment(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "apc.toml"), `version = 1
[clients]
[pod]
name = "demo"
labels = {}
[services.web]
image = "example/web"
command = []
environment = ["SECRET=sample", "FROM_HOST"]
volumes = ["./missing:/mnt:ro", "cache:/var/cache", "/scratch"]
ports = ["[::1]:8090-8091:80-81/tcp", "127.0.0.1::80", "80"]
[services.ords]
image = "example/ords"
[downloads.archive]
source = "./missing.zip"
target = "downloads/archive.zip"
extract_to = "./unpacked"
[downloads.windows]
source = 'C:\downloads\file.zip'
target = "downloads/windows.zip"
[certificates.web]
san = ["localhost", "ords.localhost", "127.0.0.1", "::1"]
[certificates.ords]
key_algorithm = "rsa"
[[commands]]
name = 'repeat-{{env.web.SECRET}}'
command = ["echo"]
[[commands]]
name = 'greet'
command = ["echo", "hello"]
arguments = ["<guest name>", "[{{cwd}}]", "[{{env.web.SECRET}}]"]
description = """
Say hello.

Pass a name to greet someone.
"""
[[commands]]
name = 'echo'
command = ["echo"]
arguments = []
`)
	export := filepath.Join(dir, ".apc/config.json")
	writeFile(t, export, "previous export")
	project, err := config.Load(t.Context(), config.Options{Directory: dir})
	if err != nil {
		t.Fatal(err)
	}
	want := `{
	  "version": 1,
	  "clients": {},
	  "pod": {"name": "demo", "labels": {}},
	  "env": {"web": {"SECRET": "sample"}, "ords": {}},
	  "services": {"web": {
	    "image": "example/web",
	    "command": [],
	    "environment": ["SECRET=sample", "FROM_HOST"],
	    "volumes": ["./missing:/mnt:ro", "cache:/var/cache", "/scratch"],
	    "ports": ["[::1]:8090-8091:80-81/tcp", "127.0.0.1::80", "80"]
	  }, "ords": {"image": "example/ords"}},
	  "downloads": {
	    "archive": {"source": "./missing.zip", "target": "downloads/archive.zip", "extract_to": "./unpacked"},
	    "windows": {"source": "C:\\downloads\\file.zip", "target": "downloads/windows.zip"}
	  },
	  "certificates": {"web": {"san": ["localhost", "ords.localhost", "127.0.0.1", "::1"]}, "ords": {"key_algorithm": "rsa"}},
	  "commands": [
	    {"name": "repeat-{{env.web.SECRET}}", "command": ["echo"]},
	    {"name": "greet", "command": ["echo", "hello"], "arguments": ["<guest name>", "[{{cwd}}]", "[{{env.web.SECRET}}]"], "description": "Say hello.\n\nPass a name to greet someone.\n"},
	    {"name": "echo", "command": ["echo"], "arguments": []}
	  ]
	}`
	var gotJSON, wantJSON any
	if err := json.Unmarshal([]byte(readFile(t, export)), &gotJSON); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &wantJSON); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotJSON, wantJSON) {
		t.Fatalf("export = %#v, want %#v", gotJSON, wantJSON)
	}
	greet, ok := project.LookupCommand("greet")
	if want := []string{"<guest name>", "[{{cwd}}]", "[{{env.web.SECRET}}]"}; !ok || !reflect.DeepEqual(greet.Arguments, want) {
		t.Errorf("runtime argument labels = %q, want %q", greet.Arguments, want)
	}
	if got := project.Services["web"].Volumes[0]; got != filepath.Join(project.Directory, "missing")+":/mnt:ro" {
		t.Errorf("runtime bind mount = %q", got)
	}
	download := project.Downloads["archive"]
	if download.Source != filepath.Join(project.Directory, "missing.zip") ||
		download.Target != filepath.Join(project.Directory, "downloads", "archive.zip") ||
		*download.ExtractTo != filepath.Join(project.Directory, "unpacked") || download.FetchAlways {
		t.Error("runtime download paths or defaults differ")
	}
	cert := project.Certificates["web"]
	if *cert.CertPath != filepath.Join(project.Directory, "certificates", "leaf-web.crt") ||
		*cert.KeyPath != filepath.Join(project.Directory, "certificates", "leaf-web.key") {
		t.Error("runtime certificate defaults differ")
	}
	assertAbsent(t, filepath.Join(dir, ".apc", "state.json"))
	assertAbsent(t, filepath.Join(dir, ".apc", "lock"))
	assertAbsent(t, filepath.Join(dir, "certificates"))
	assertAbsent(t, filepath.Join(dir, "downloads"))
}

func TestValidationPreservesExport(t *testing.T) {
	for _, tt := range []struct {
		name, input string
		want        []string
	}{
		{"syntax", minimal + "environment = ['DO_NOT_PRINT',\n", []string{"parse configuration", "line"}},
		{"duplicate key", minimal + "image = 'DO_NOT_PRINT'\n", []string{"parse configuration", "line"}},
		{"version type", strings.Replace(minimal, "version = 1", "version = 1.0", 1), []string{"validate configuration", "version", "line"}},
		{"unsupported version", strings.Replace(minimal, "version = 1", "version = 2", 1), []string{"version"}},
		{"unknown key", minimal + "unknown = 'DO_NOT_PRINT'\n", []string{"services.web.unknown", "line 6"}},
		{"unknown key case", minimal + "Image = 'DO_NOT_PRINT'\n", []string{"services.web.Image", "unknown field"}},
		{"pod missing", "version = 1\n[services.web]\nimage = 'example/web'\n", []string{"pod", "required"}},
		{"pod name", strings.Replace(minimal, "'demo'", "'DEMO'", 1), []string{"pod.name"}},
		{"infra pod", strings.Replace(minimal, "'demo'", "'infra'", 1), []string{"pod.name"}},
		{"reserved label", minimal + "[pod.labels]\n'apc.project_id' = 'DO_NOT_PRINT'\n", []string{"pod.labels"}},
		{"label type", minimal + "[pod.labels]\nuser = 1\n", []string{"pod.labels.user", "line"}},
		{"no service", "version = 1\n[pod]\nname = 'demo'\n[services]\n", []string{"services", "at least one"}},
		{"image missing", strings.Replace(minimal, "image = 'example/web'", "", 1), []string{"services.web.image", "required"}},
		{"image type", strings.Replace(minimal, "'example/web'", "false", 1), []string{"services.web.image", "line"}},
		{"arrays of tables", strings.Replace(minimal, "[services.web]", "[[services.web]]", 1), []string{"services.web", "line"}},
		{"environment type", minimal + "environment = ['DO_NOT_PRINT', 7]\n", []string{"services.web.environment", "line"}},
		{"missing environment target", minimal + "command = ['{{env.web.DO_NOT_PRINT}}']\n", []string{"services.web.command[0]", "no explicit assignment"}},
		{"environment reference to host entry", minimal + "environment = ['HOST', 'TEST={{env.web.HOST}}']\n", []string{"services.web.environment[1]", "no explicit assignment"}},
		{"environment reference wrong case", minimal + "environment = ['Key=DO_NOT_PRINT', 'TEST={{env.web.KEY}}']\n", []string{"services.web.environment[1]", "no explicit assignment"}},
		{"malformed environment reference", minimal + "environment = ['TEST={{env.web.DO_NOT_PRINT }}']\n", []string{"services.web.environment[0]", "malformed environment reference"}},
		{"unclosed environment reference", minimal + "command = ['{{env.web.DO_NOT_PRINT']\n", []string{"services.web.command[0]", "malformed environment reference"}},
		{"environment reference in assignment name", minimal + "environment = ['{{env.web.DO_NOT_PRINT}}=x']\n", []string{"services.web.environment[0]", "after '='"}},
		{"environment reference in bare entry", minimal + "environment = ['{{env.web.DO_NOT_PRINT}}']\n", []string{"services.web.environment[0]", "after '='"}},
		{"environment reference cycle", minimal + "environment = ['A={{env.app.B}}']\n[clients.app]\nimage = 'example/app'\nenvironment = ['B=DO_NOT_PRINT{{env.web.A}}']\n", []string{"services.web.environment[0]", "clients.app.environment[0]", "cycle"}},
		{"generated environment field in TOML", minimal + "[env.web]\nX = 'DO_NOT_PRINT'\n", []string{"unknown field", "env"}},
		{"infra service", strings.Replace(minimal, "services.web", "services.infra", 1), []string{"services.infra"}},
		{"invalid client name", minimal + "[clients.app_1]\nimage = 'example/app'\n", []string{"clients.app_1"}},
		{"long client name", minimal + "[clients." + strings.Repeat("x", 61) + "]\nimage = 'example/app'\n", []string{"clients."}},
		{"shared name", minimal + "[clients.web]\nimage = 'example/app'\n", []string{"clients.web"}},
		{"bad port number", minimal + "ports = ['65536:80']\n", []string{"services.web.ports[0]"}},
		{"zero port number", minimal + "ports = ['0:80']\n", []string{"services.web.ports[0]"}},
		{"bad port protocol", minimal + "ports = ['80/DO_NOT_PRINT']\n", []string{"services.web.ports[0]"}},
		{"bad port range", minimal + "ports = ['80-82:80-81']\n", []string{"services.web.ports[0]"}},
		{"bad host IP", minimal + "ports = ['DO_NOT_PRINT:8080:80']\n", []string{"services.web.ports[0]"}},
		{"shared port range", minimal + "ports = ['127.0.0.1:8080-8082:80-82']\n[clients.app]\nimage = 'example/app'\nports = ['[::1]:8081:90/udp']\n", []string{"services.web.ports[0]", "clients.app.ports[0]"}},
		{"bad mount path", minimal + "volumes = ['./DO_NOT_PRINT:relative']\n", []string{"services.web.volumes[0]"}},
		{"bad mount options", minimal + "volumes = ['data:/data:DO_NOT_PRINT']\n", []string{"services.web.volumes[0]"}},
		{"conflicting mount options", minimal + "volumes = ['data:/data:ro,rw']\n", []string{"services.web.volumes[0]"}},
		{"unsupported scheme", minimal + "[downloads.x]\nsource = 'ftp://DO_NOT_PRINT'\ntarget = 'file'\n", []string{"downloads.x.source"}},
		{"missing URL host", minimal + "[downloads.x]\nsource = 'https:///DO_NOT_PRINT'\ntarget = 'file'\n", []string{"downloads.x.source"}},
		{"unused certificate", minimal + "[certificates.db]\n", []string{"certificates.db"}},
		{"bad SAN", minimal + "[certificates.web]\nsan = ['DO_NOT_PRINT.local']\n", []string{"certificates.web.san[0]"}},
		{"unknown leaf key algorithm", minimal + "[certificates.web]\nkey_algorithm = 'DO_NOT_PRINT'\n", []string{"certificates.web.key_algorithm"}},
		{"empty leaf key algorithm", minimal + "[certificates.web]\nkey_algorithm = ''\n", []string{"certificates.web.key_algorithm"}},
		{"mutually exclusive targets", minimal + "[[commands]]\nname = 'xx'\ncommand = ['echo']\nservice = 'web'\nclient = 'DO_NOT_PRINT'\n", []string{"commands[0]", "at most one"}},
		{"unknown service target", minimal + "[[commands]]\nname = 'xx'\ncommand = ['echo']\nservice = 'DO_NOT_PRINT'\n", []string{"commands[0].service"}},
		{"unknown client target", minimal + "[[commands]]\nname = 'xx'\ncommand = ['echo']\nclient = 'DO_NOT_PRINT'\n", []string{"commands[0].client"}},
		{"empty command", minimal + "[[commands]]\nname = 'xx'\ncommand = []\n", []string{"commands[0].command"}},
		{"unwrapped argument label", minimal + "[[commands]]\nname = 'xx'\ncommand = ['echo']\narguments = ['DO_NOT_PRINT']\n", []string{"commands[0].arguments[0]", "expected"}},
		{"blank argument label", minimal + "[[commands]]\nname = 'xx'\ncommand = ['echo']\narguments = ['[ ]']\n", []string{"commands[0].arguments[0]", "nonblank"}},
		{"required follows optional", minimal + "[[commands]]\nname = 'xx'\ncommand = ['echo']\narguments = ['[extra]', '<name>']\n", []string{"commands[0].arguments[1]", "required arguments must precede optional arguments"}},
		{"legacy command table", minimal + "[commands.x]\ncommand = ['echo']\n", []string{"commands must be an array of tables", "[[commands]]"}},
		{"empty legacy commands table", minimal + "[commands]\n", []string{"commands must be an array of tables", "[[commands]]"}},
		{"missing command name", minimal + "[[commands]]\ncommand = ['echo']\n", []string{"commands[0].name", "required field missing"}},
		{"mis-cased command name field", minimal + "[[commands]]\nName = 'xx'\ncommand = ['echo']\n", []string{"commands[0].Name", "unknown field"}},
		{"single-character command name", minimal + "[[commands]]\nname = 'x'\ncommand = ['echo']\n", []string{"commands[0].name", "must match"}},
		{"flag-like expanded command name", minimal + "environment = ['NAME=--sample']\n[[commands]]\nname = '{{env.web.NAME}}'\ncommand = ['echo']\n", []string{"commands[0].name", "must match"}},
		{"hidden completion command name", minimal + "[[commands]]\nname = '__complete'\ncommand = ['echo']\n", []string{"commands[0].name", "must match"}},
		{"invalid expanded command name", minimal + "environment = ['NAME=DO_NOT_PRINT']\n[[commands]]\nname = '{{env.web.NAME}}'\ncommand = ['echo']\n", []string{"commands[0].name", "must match"}},
		{"duplicate expanded command name", minimal + "environment = ['NAME=run']\n[[commands]]\nname = 'run'\ncommand = ['echo']\n[[commands]]\nname = '{{env.web.NAME}}'\ncommand = ['echo']\n", []string{"commands[0].name", "commands[1].name", "duplicate command name"}},
		{"reserved expanded command name", minimal + "environment = ['NAME=help']\n[[commands]]\nname = '{{env.web.NAME}}'\ncommand = ['echo']\n", []string{"commands[0].name", "reserved"}},
		{"missing command name reference", minimal + "[[commands]]\nname = '{{env.web.DO_NOT_PRINT}}'\ncommand = ['echo']\n", []string{"commands[0].name", "no explicit assignment"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "apc.toml"), tt.input)
			export := filepath.Join(dir, ".apc/config.json")
			writeFile(t, export, "previous export")
			project, err := config.Load(t.Context(), config.Options{Directory: dir, ReservedCommands: []string{"help"}})
			checkError(t, err, append(tt.want, "apc.toml")...)
			if strings.Contains(err.Error(), "DO_NOT_PRINT") {
				t.Fatalf("diagnostic exposed a configuration value: %v", err)
			}
			if project != nil || readFile(t, export) != "previous export" {
				t.Fatal("invalid configuration replaced the previous export or returned a project")
			}
		})
	}
}

func TestManagedResourceOverlaps(t *testing.T) {
	for _, tt := range []struct {
		name, extra, want string
		setup             func(*testing.T, string)
	}{
		{"config directory", "[downloads.demo]\nsource = 'missing'\ntarget = 'archive'\nextract_to = '.'", "extract_to", nil},
		{"config ancestor", "[downloads.demo]\nsource = 'missing'\ntarget = 'archive'\nextract_to = '..'", "extract_to", nil},
		{"actual selected config", "[downloads.demo]\nsource = 'missing'\ntarget = 'selected.toml'", "selected configuration", nil},
		{"default config", "[downloads.demo]\nsource = 'missing'\ntarget = 'apc.toml'", "apc.toml", nil},
		{"export", "[downloads.demo]\nsource = 'missing'\ntarget = '.apc/config.json'", ".apc/config.json", nil},
		{"state file", "[downloads.demo]\nsource = 'missing'\ntarget = '.apc/state.json'", ".apc/state.json", nil},
		{"lock file", "[downloads.demo]\nsource = 'missing'\ntarget = '.apc/state.lock'", ".apc/state.lock", nil},
		{"managed directory", "[downloads.demo]\nsource = 'missing'\ntarget = 'archive'\nextract_to = '.apc'", ".apc", nil},
		{"arbitrary file in managed directory", "[certificates.web]\nkey_path = '.apc/nested/key'", ".apc", nil},
		{"download paths", "[downloads.demo]\nsource = 'missing'\ntarget = 'unpacked/archive'\nextract_to = 'unpacked'", "downloads.demo.target", nil},
		{"leaf default", "[downloads.demo]\nsource = 'missing'\ntarget = 'certificates/leaf-web.crt'\n[certificates.web]", "certificates.web.cert_path", nil},
		{"leaf key and cert", "[certificates.web]\ncert_path = 'leaf'\nkey_path = 'leaf'", "certificates.web.key_path", nil},
		{"root CA output", "[downloads.demo]\nsource = 'missing'\ntarget = 'certificates/root-ca.key'", "root CA key", nil},
		{"hard link", "[downloads.demo]\nsource = 'missing'\ntarget = 'alias'", "selected configuration", func(t *testing.T, dir string) {
			makeLink(t, os.Link, filepath.Join(dir, "selected.toml"), filepath.Join(dir, "alias"))
		}},
		{"symlink ancestor", "[downloads.demo]\nsource = 'missing'\ntarget = 'alias/child'", ".apc/state.json", func(t *testing.T, dir string) {
			makeLink(t, os.Symlink, filepath.Join(dir, ".apc/state.json"), filepath.Join(dir, "alias"))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "selected.toml"), minimal+tt.extra+"\n")
			if tt.setup != nil {
				tt.setup(t, dir)
			}
			_, err := config.Load(t.Context(), config.Options{Directory: dir, Path: "selected.toml"})
			checkError(t, err, "path overlaps", tt.want)
			assertAbsent(t, filepath.Join(dir, ".apc/config.json"))
		})
	}
}

func TestManagedResourceCaseAliases(t *testing.T) {
	for _, tt := range []struct {
		name          string
		managedExists bool
	}{
		{"existing directory", true},
		{"first load", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			probe := filepath.Join(dir, "probe")
			writeFile(t, filepath.Join(probe, ".APC", "marker"), "")
			projectDir := filepath.Join(dir, "project")
			if tt.managedExists {
				writeFile(t, filepath.Join(projectDir, ".apc", "marker"), "")
			}
			writeFile(t, filepath.Join(projectDir, "apc.toml"), minimal+
				"[downloads.demo]\nsource = 'missing'\ntarget = '.APC/new/archive'\n")
			_, err := config.Load(t.Context(), config.Options{Directory: projectDir})
			if hasCaseAlias(t, probe) {
				checkError(t, err, "path overlaps")
				assertAbsent(t, filepath.Join(projectDir, ".apc/config.json"))
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestManagedResourceRejectsAliasedProjectAncestor(t *testing.T) {
	dir := t.TempDir()
	projectDir := filepath.Join(dir, "project")
	writeFile(t, filepath.Join(projectDir, "apc.toml"), minimal+
		"[downloads.demo]\nsource = 'missing'\ntarget = 'archive'\nextract_to = '../PROJECT'\n")
	if _, err := os.Stat(filepath.Join(dir, "PROJECT")); errors.Is(err, os.ErrNotExist) {
		t.Skip("requires a case-insensitive filesystem")
	} else if err != nil {
		t.Fatal(err)
	}
	_, err := config.Load(t.Context(), config.Options{Directory: projectDir})
	checkError(t, err, "path overlaps")
	assertAbsent(t, filepath.Join(projectDir, ".apc/config.json"))
}

func TestValidationDefersDestinationAvailability(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "apc.toml"), minimal+
		"[downloads.x]\nsource = 'missing'\ntarget = 'downloads/data'\n")
	writeFile(t, filepath.Join(dir, "downloads"), "existing file")
	if _, err := config.Load(t.Context(), config.Options{Directory: dir}); err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(dir, "downloads")) != "existing file" {
		t.Fatal("validation modified the download parent")
	}
}

func TestExportRejectsSourceAliases(t *testing.T) {
	for _, tt := range []struct {
		name, source string
		link         func(string, string) error
	}{
		{"hard link", "selected.toml", os.Link},
		{"symlink", "selected.toml", os.Symlink},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, tt.source)
			export := filepath.Join(dir, ".apc/config.json")
			writeFile(t, source, minimal)
			if err := os.Mkdir(filepath.Dir(export), 0o700); err != nil {
				t.Fatal(err)
			}
			makeLink(t, tt.link, source, export)
			_, err := config.Load(t.Context(), config.Options{Directory: dir, Path: tt.source})
			checkError(t, err, "publish", "aliases the selected configuration")
			if readFile(t, source) != minimal || readFile(t, export) != minimal {
				t.Fatal("source or alias changed")
			}
		})
	}
}

func TestLoadRejectsSymlinkAtAPCDirectory(t *testing.T) {
	dir, target := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(dir, "apc.toml"), minimal)
	previous := filepath.Join(target, "config.json")
	writeFile(t, previous, "previous export")
	makeLink(t, os.Symlink, target, filepath.Join(dir, ".apc"))

	_, err := config.Load(t.Context(), config.Options{Directory: dir})
	checkError(t, err, "publish", "expected directory entry")
	if got := readFile(t, previous); got != "previous export" {
		t.Fatalf("export through symlink changed: %q", got)
	}
}

func TestDiscoverySkipsAPCDirectory(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "apc.toml"), minimal)
	writeFile(t, filepath.Join(dir, ".apc", "apc.toml"), "invalid TOML")
	if _, err := config.Load(t.Context(), config.Options{Directory: dir}); err != nil {
		t.Fatal(err)
	}
}

func TestLoadAndPublishLeaveLegacyOutputsInPlace(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "apc.toml"), minimal)
	legacy := map[string]string{
		"apc.json":       "old export",
		"apc.lock":       "old lock",
		"apc.state.json": "old snapshot",
	}
	for name, contents := range legacy {
		writeFile(t, filepath.Join(dir, name), contents)
	}
	if _, err := config.Load(t.Context(), config.Options{Directory: dir}); err != nil {
		t.Fatal(err)
	}
	readFile(t, filepath.Join(dir, ".apc/config.json"))
	if _, err := projectstate.Read(dir); !errors.Is(err, projectstate.ErrMissing) {
		t.Fatalf("read state before first publication = %v, want missing state", err)
	}
	if err := projectstate.WithLock(t.Context(), dir, func(locked *projectstate.Locked) error {
		return locked.Publish(projectstate.Records{})
	}); err != nil {
		t.Fatal(err)
	}
	readFile(t, filepath.Join(dir, ".apc/state.json"))
	for name, want := range legacy {
		if got := readFile(t, filepath.Join(dir, name)); got != want {
			t.Errorf("legacy %s changed to %q", name, got)
		}
	}
}

func TestDiscoveryUsesFilesystemIdentityForAPCDirectory(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".APC", "apc.toml"), minimal)
	if hasCaseAlias(t, dir) {
		writeFile(t, filepath.Join(dir, "apc.toml"), minimal)
	}
	if _, err := config.Load(t.Context(), config.Options{Directory: dir}); err != nil {
		t.Fatal(err)
	}
}

func hasCaseAlias(t *testing.T, dir string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, ".apc"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func TestConcurrentLoadsPublishCompleteSnapshots(t *testing.T) {
	dir := t.TempDir()
	export := filepath.Join(dir, ".apc/config.json")
	options := []config.Options{
		{Directory: dir, Path: "one.toml"},
		{Directory: dir, Path: "two.toml"},
	}
	documents := make(map[string]bool)
	for _, opt := range options {
		name := strings.TrimSuffix(opt.Path, ".toml")
		input := strings.Replace(minimal, "name = 'demo'", fmt.Sprintf("name = '%s'", name), 1)
		input += fmt.Sprintf("environment = [%q]\n", "VALUE="+strings.Repeat(name, 16<<10))
		writeFile(t, filepath.Join(dir, opt.Path), input)
		if _, err := config.Load(t.Context(), opt); err != nil {
			t.Fatal(err)
		}
		documents[readFile(t, export)] = true
	}
	if len(documents) != len(options) {
		t.Fatal("test inputs did not produce distinct exports")
	}

	var writers sync.WaitGroup
	errs := make(chan error, len(options))
	for _, opt := range options {
		writers.Go(func() {
			for range 20 {
				if _, err := config.Load(t.Context(), opt); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	done := make(chan struct{})
	go func() {
		writers.Wait()
		close(errs)
		close(done)
	}()
	for reading := true; reading; {
		select {
		case <-done:
			reading = false
		default:
			data, err := os.ReadFile(export)
			if err != nil || !documents[string(data)] {
				t.Errorf("observed an incomplete export during publication: %d bytes, %v", len(data), err)
				reading = false
			}
		}
	}
	<-done
	for err := range errs {
		t.Error(err)
	}
	if !documents[readFile(t, export)] {
		t.Fatal("final export did not match a complete snapshot")
	}
}

func TestCanceledLoad(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "apc.toml"), minimal)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := config.Load(ctx, config.Options{Directory: dir})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	assertAbsent(t, filepath.Join(dir, ".apc/config.json"))
}

func checkError(t *testing.T, err error, want ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %v", want)
	}
	for _, word := range want {
		if !strings.Contains(err.Error(), word) {
			t.Errorf("error %q does not contain %q", err, word)
		}
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %q to be absent, got %v", path, err)
	}
}

func canonicalPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func makeLink(t *testing.T, link func(string, string) error, source, dest string) {
	t.Helper()
	if err := link(source, dest); err != nil {
		t.Skipf("could not create fixture link: %v", err)
	}
}
