// Package config loads APC project configuration and publishes its JSON export.
package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/ogobrecht/apc/internal/projectstate"
)

const configName = "apc.toml"
const exportName = "config.json"

// Options selects a project and supplies the CLI's reserved command names.
type Options struct {
	Directory        string // Base directory for discovery and relative explicit paths. Defaults to the working directory.
	Path             string // Explicit configuration path. An empty path enables discovery.
	ReservedCommands []string
}

// Project is a validated project configuration with runtime paths and defaults.
type Project struct {
	Path         string                 `toml:"-"`
	Directory    string                 `toml:"-"`
	Version      int64                  `toml:"version" required:"true"`
	Pod          Pod                    `toml:"pod" required:"true"`
	Services     map[string]Container   `toml:"services" required:"true"`
	Clients      map[string]Container   `toml:"clients"`
	Downloads    map[string]Download    `toml:"downloads"`
	Certificates map[string]Certificate `toml:"certificates"`
	Commands     []Command              `toml:"commands"` // Sorted by expanded name after loading.
}

// Pod defines the project's Podman pod.
type Pod struct {
	Name   string            `toml:"name" required:"true"`
	Labels map[string]string `toml:"labels"`
}

// Container defines a long-lived service or an on-demand client.
type Container struct {
	Image       string   `toml:"image" required:"true"`
	Command     []string `toml:"command"`
	Environment []string `toml:"environment"`
	Ports       []string `toml:"ports"`
	Volumes     []string `toml:"volumes"`
}

// Download defines a remote or local source and its managed destinations.
type Download struct {
	Source      string  `toml:"source" required:"true"`
	Target      string  `toml:"target" required:"true"`
	ExtractTo   *string `toml:"extract_to"`
	FetchAlways bool    `toml:"fetch_always"`
}

const (
	// CertificateKeyECDSA selects an ECDSA leaf key and is the default.
	CertificateKeyECDSA = "ecdsa"
	// CertificateKeyRSA selects an RSA leaf key.
	CertificateKeyRSA = "rsa"
)

// Certificate defines leaf certificate settings for a service.
type Certificate struct {
	SAN          []string `toml:"san"`
	CertPath     *string  `toml:"cert_path"`
	KeyPath      *string  `toml:"key_path"`
	KeyAlgorithm *string  `toml:"key_algorithm"`
}

// EffectiveKeyAlgorithm returns the configured leaf key algorithm or its default.
func (c Certificate) EffectiveKeyAlgorithm() string {
	if c.KeyAlgorithm != nil {
		return *c.KeyAlgorithm
	}
	return CertificateKeyECDSA
}

// Command defines a custom command, its help metadata, and its optional container target.
type Command struct {
	Name        string   `toml:"name" required:"true"`
	Command     []string `toml:"command" required:"true"`
	Description string   `toml:"description"`
	Arguments   []string `toml:"arguments" expand:"-"`
	Service     *string  `toml:"service"`
	Client      *string  `toml:"client"`
}

// DisplayDescription returns the command description without surrounding line breaks.
// Whitespace-only descriptions are omitted.
func (c Command) DisplayDescription() string {
	if strings.TrimSpace(c.Description) == "" {
		return ""
	}
	return strings.Trim(c.Description, "\r\n")
}

// RequiredArgumentCount returns the number of required labels in a validated command.
func (c Command) RequiredArgumentCount() int {
	for i, label := range c.Arguments {
		if isOptionalArgumentLabel(label) {
			return i
		}
	}
	return len(c.Arguments)
}

// LookupCommand finds a custom command by its expanded name.
func (p *Project) LookupCommand(name string) (Command, bool) {
	for _, command := range p.Commands {
		if command.Name == name {
			return command, true
		}
	}
	return Command{}, false
}

// Load reads one TOML snapshot and returns the validated project after publishing .apc/config.json.
func Load(ctx context.Context, options Options) (*Project, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := selectConfig(options.Directory, options.Path)
	if err != nil {
		return nil, fmt.Errorf("discover configuration: %w", err)
	}

	data, source, err := readConfig(path)
	if err != nil {
		return nil, fmt.Errorf("read configuration %q: %w", path, err)
	}
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse configuration %q: %w", path, decodeDiagnostic(err, "invalid TOML"))
	}
	if _, isTable := raw["commands"].(map[string]any); isTable {
		return nil, fmt.Errorf("validate configuration %q: commands must be an array of tables ([[commands]])", path)
	}

	project := &Project{Path: path, Directory: filepath.Dir(path)}
	decoder := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields()
	if err := decoder.Decode(project); err != nil {
		return nil, fmt.Errorf("validate configuration %q: %w", path, decodeDiagnostic(err, "value has the wrong type or shape"))
	}
	if err := checkFields(raw, reflect.TypeFor[Project](), ""); err != nil {
		return nil, fmt.Errorf("validate configuration %q: %w", path, err)
	}

	export := filepath.Join(project.Directory, projectstate.DirectoryName, exportName)
	publishError := func(err error) error {
		return fmt.Errorf("publish %q for configuration %q: %w", export, path, err)
	}
	root, err := os.OpenRoot(project.Directory)
	if err != nil {
		return nil, publishError(err)
	}
	defer root.Close()
	dir, err := projectstate.OpenDirectory(root, false)
	// Report a source alias before checking overlaps between managed paths.
	switch {
	case err == nil:
		defer dir.Close()
		if err := checkExportAlias(dir, source); err != nil {
			return nil, publishError(err)
		}
	case !errors.Is(err, projectstate.ErrMissing):
		return nil, publishError(err)
	}
	placeholders, err := project.expandPlaceholders()
	if err != nil {
		return nil, fmt.Errorf("validate configuration %q: %w", path, err)
	}
	if err := project.validate(options.ReservedCommands); err != nil {
		return nil, fmt.Errorf("validate configuration %q: %w", path, err)
	}
	resources, err := project.resolveResources()
	if err == nil {
		err = checkOverlaps(resources, filepath.Dir(export))
	}
	if err != nil {
		return nil, fmt.Errorf("validate configuration %q: %w", path, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, publishError(err)
	}
	if dir == nil {
		dir, err = projectstate.OpenDirectory(root, true)
		if err != nil {
			return nil, publishError(err)
		}
		defer dir.Close()
		// Now that the directory exists, check for aliases whose filesystem
		// identity could not be established during the preflight.
		if err := checkOverlaps(resources, filepath.Dir(export)); err != nil {
			return nil, fmt.Errorf("validate configuration %q: %w", path, err)
		}
	}
	raw["env"] = placeholders.resolved
	if err := publishJSON(ctx, root, dir, raw, source, (*os.Root).Rename); err != nil {
		return nil, publishError(err)
	}
	slices.SortFunc(project.Commands, func(a, b Command) int { return strings.Compare(a.Name, b.Name) })
	return project, nil
}

// expandStrings walks decoded TOML values and skips map keys and fields marked as literal or runtime-only.
func expandStrings(value reflect.Value, path string, expand func(string, string) (string, error)) error {
	switch value.Kind() {
	case reflect.String:
		expanded, err := expand(value.String(), path)
		if err != nil {
			return err
		}
		value.SetString(expanded)
	case reflect.Pointer:
		if !value.IsNil() {
			return expandStrings(value.Elem(), path, expand)
		}
	case reflect.Struct:
		for i := range value.NumField() {
			tag := value.Type().Field(i).Tag
			if key := tag.Get("toml"); key != "-" && tag.Get("expand") != "-" {
				if err := expandStrings(value.Field(i), childPath(path, key), expand); err != nil {
					return err
				}
			}
		}
	case reflect.Slice:
		for i := range value.Len() {
			if err := expandStrings(value.Index(i), fmt.Sprintf("%s[%d]", path, i), expand); err != nil {
				return err
			}
		}
	case reflect.Map:
		keys := value.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
		entry := reflect.New(value.Type().Elem()).Elem()
		for _, key := range keys {
			entry.Set(value.MapIndex(key))
			if err := expandStrings(entry, childPath(path, key.String()), expand); err != nil {
				return err
			}
			value.SetMapIndex(key, entry)
		}
	}
	return nil
}

func selectConfig(dir, explicit string) (string, error) {
	if filepath.IsAbs(explicit) {
		return resolveConfig(explicit)
	}
	base, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if explicit != "" {
		// Keep any ".." after a symlink for EvalSymlinks to interpret.
		return resolveConfig(base + string(filepath.Separator) + explicit)
	}
	return discoverConfig(base)
}

func discoverConfig(base string) (string, error) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return "", err
	}
	var candidates []string
	for _, entry := range entries {
		switch {
		case entry.Name() == configName && entry.Type().IsRegular():
			candidates = append(candidates, filepath.Join(base, configName))
		case entry.IsDir() && entry.Name() != projectstate.DirectoryName:
			if strings.EqualFold(entry.Name(), projectstate.DirectoryName) {
				reserved, err := os.Lstat(filepath.Join(base, projectstate.DirectoryName))
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return "", err
				}
				if err == nil {
					info, err := entry.Info()
					if err != nil {
						return "", err
					}
					if os.SameFile(reserved, info) {
						continue
					}
				}
			}
			path := filepath.Join(base, entry.Name(), configName)
			info, err := os.Lstat(path)
			switch {
			case err == nil && info.Mode().IsRegular():
				candidates = append(candidates, path)
			case err != nil && !errors.Is(err, os.ErrNotExist):
				return "", err
			}
		}
	}
	switch len(candidates) {
	case 0:
		return "", fmt.Errorf("no %s found in %q or its immediate subdirectories", configName, base)
	case 1:
		return resolveConfig(candidates[0])
	default:
		slices.Sort(candidates)
		for i, path := range candidates {
			candidates[i] = strconv.Quote(path)
		}
		return "", fmt.Errorf("found multiple %s files; keep exactly one or use --config: %s", configName, strings.Join(candidates, ", "))
	}
}

func resolveConfig(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", path, err)
	}
	return resolved, nil
}

func readConfig(path string) ([]byte, os.FileInfo, error) {
	// Check before opening to avoid blocking on an existing FIFO, then check
	// the opened file for the identity used by the export alias checks.
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("expected a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("expected a regular file")
	}
	data, err := io.ReadAll(file)
	return data, info, err
}

// decodeDiagnostic keeps field names and positions without including source values.
func decodeDiagnostic(err error, message string) error {
	var unknown *toml.StrictMissingError
	if errors.As(err, &unknown) {
		diagnostics := make([]error, 0, len(unknown.Errors))
		for _, field := range unknown.Errors {
			line, column := field.Position()
			diagnostics = append(diagnostics, fmt.Errorf("unknown field %s at line %d, column %d", keyPath(field.Key()), line, column))
		}
		return errors.Join(diagnostics...)
	}
	var decode *toml.DecodeError
	if errors.As(err, &decode) {
		line, column := decode.Position()
		if key := keyPath(decode.Key()); key != "" {
			return fmt.Errorf("%s: %s at line %d, column %d", key, message, line, column)
		}
		return fmt.Errorf("%s at line %d, column %d", message, line, column)
	}
	return errors.New(message)
}

// The TOML decoder matches struct fields case-insensitively and does not
// enforce required fields. Check both against the original keys.
func checkFields(raw any, schema reflect.Type, path string) error {
	if entries, ok := raw.([]any); ok && schema.Kind() == reflect.Slice {
		for i, entry := range entries {
			if err := checkFields(entry, schema.Elem(), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
		return nil
	}
	table, ok := raw.(map[string]any)
	if !ok {
		return nil // The typed decoder checks value types.
	}
	switch schema.Kind() {
	case reflect.Map:
		for _, key := range sortedKeys(table) {
			if err := checkFields(table[key], schema.Elem(), childPath(path, key)); err != nil {
				return err
			}
		}
	case reflect.Struct:
		fields := make(map[string]reflect.StructField)
		for field := range schema.Fields() {
			key := field.Tag.Get("toml")
			if key != "-" {
				fields[key] = field
			}
		}
		for _, key := range sortedKeys(table) {
			next := childPath(path, key)
			field, ok := fields[key]
			if !ok {
				return fmt.Errorf("%s: unknown field", next)
			}
			if err := checkFields(table[key], field.Type, next); err != nil {
				return err
			}
		}
		for _, key := range sortedKeys(fields) {
			if _, present := table[key]; !present && fields[key].Tag.Get("required") == "true" {
				return fmt.Errorf("%s: required field missing", childPath(path, key))
			}
		}
	}
	return nil
}

func childPath(parent, key string) string {
	if !fieldName.MatchString(key) {
		key = strconv.Quote(key)
	}
	if parent == "" {
		return key
	}
	return parent + "." + key
}

func keyPath(keys []string) string {
	var path string
	for _, key := range keys {
		path = childPath(path, key)
	}
	return path
}
