package config

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"unicode"
)

const cwdPlaceholder = "{{cwd}}"
const envPrefix = "{{env."

type envAssignment struct {
	field string
	value string
	// An equals sign from {{cwd}} in an assignment name can move part of
	// the expanded name into the value. Keep that text literal.
	literalPrefix string
}

type envReference struct {
	name string
	key  string
}

type placeholderResolver struct {
	workingDirectory func() (string, error)
	assignments      map[string]map[string]envAssignment
	resolved         map[string]map[string]string
	resolving        map[envReference]bool
	referencedValues map[string]struct{}
	referencedFields map[string]struct{}
}

func (p *Project) expandPlaceholders() (*placeholderResolver, error) {
	resolver := placeholderResolver{
		workingDirectory: sync.OnceValues(os.Getwd),
		assignments:      make(map[string]map[string]envAssignment),
		resolved:         make(map[string]map[string]string),
		resolving:        make(map[envReference]bool),
		referencedValues: make(map[string]struct{}),
		referencedFields: make(map[string]struct{}),
	}
	if err := resolver.collectEnvironment("services", p.Services); err != nil {
		return nil, err
	}
	if err := resolver.collectEnvironment("clients", p.Clients); err != nil {
		return nil, err
	}
	if err := expandStrings(reflect.ValueOf(p), "", resolver.expand); err != nil {
		return nil, err
	}
	for _, name := range sortedKeys(resolver.assignments) {
		assignments := resolver.assignments[name]
		for _, key := range sortedKeys(assignments) {
			if _, err := resolver.resolve(envReference{name, key}, assignments[key].field); err != nil {
				return nil, err
			}
		}
	}
	return &resolver, nil
}

// SplitEnvironmentEntry splits a Podman environment entry and trims the
// leading spaces and tabs from its name. assigned reports whether it has an '='.
func SplitEnvironmentEntry(entry string) (key, value string, assigned bool) {
	key, value, assigned = strings.Cut(entry, "=")
	return strings.TrimLeft(key, " \t"), value, assigned
}

func (r *placeholderResolver) collectEnvironment(section string, containers map[string]Container) error {
	for _, name := range sortedKeys(containers) {
		field := childPath(section, name)
		if _, exists := r.assignments[name]; exists {
			return fmt.Errorf("%s: name is already used by a service", field)
		}
		assignments := make(map[string]envAssignment)
		r.assignments[name] = assignments
		r.resolved[name] = make(map[string]string)
		for i, entry := range containers[name].Environment {
			key, value, assigned := SplitEnvironmentEntry(entry)
			entryField := fmt.Sprintf("%s.environment[%d]", field, i)
			if strings.Contains(key, envPrefix) {
				return fmt.Errorf("%s: environment references require a position after '='", entryField)
			}
			if !assigned {
				continue
			}
			key, err := r.expand(key, entryField)
			if err != nil {
				return err
			}
			assignment := envAssignment{field: entryField, value: value}
			key, suffix, found := SplitEnvironmentEntry(key)
			if found {
				assignment.literalPrefix = suffix + "="
			}
			if key != "" {
				assignments[key] = assignment
			}
		}
	}
	return nil
}

func (r *placeholderResolver) resolve(ref envReference, field string) (string, error) {
	values := r.resolved[ref.name]
	if value, exists := values[ref.key]; exists {
		return value, nil
	}
	assignment, exists := r.assignments[ref.name][ref.key]
	if !exists {
		return "", fmt.Errorf("%s: environment reference has no explicit assignment", field)
	}
	if r.resolving[ref] {
		return "", fmt.Errorf("%s: environment reference cycle through %s", field, assignment.field)
	}
	r.resolving[ref] = true
	value, err := r.expand(assignment.value, assignment.field)
	delete(r.resolving, ref)
	if err != nil {
		return "", err
	}
	value = assignment.literalPrefix + value
	values[ref.key] = value
	return value, nil
}

// expand scans only the original string. Resolved values can contain literal braces.
func (r *placeholderResolver) expand(value, field string) (string, error) {
	start := strings.Index(value, "{{")
	if start < 0 {
		return value, nil
	}
	var expanded strings.Builder
	for start >= 0 {
		expanded.WriteString(value[:start])
		value = value[start:]
		switch {
		case strings.HasPrefix(value, cwdPlaceholder):
			directory, err := r.workingDirectory()
			if err != nil {
				return "", fmt.Errorf("%s: resolve {{cwd}}: %w", field, err)
			}
			expanded.WriteString(directory)
			value = value[len(cwdPlaceholder):]
		case strings.HasPrefix(value, envPrefix):
			path, tail, closed := strings.Cut(value[len(envPrefix):], "}}")
			name, key, found := strings.Cut(path, ".")
			if !closed || !found || name == "" || key == "" || strings.ContainsAny(path, "{}=") || strings.ContainsFunc(path, unicode.IsSpace) {
				return "", fmt.Errorf("%s: malformed environment reference", field)
			}
			resolved, err := r.resolve(envReference{name, key}, field)
			if err != nil {
				return "", err
			}
			if resolved != "" {
				r.referencedValues[resolved] = struct{}{}
				r.referencedFields[field] = struct{}{}
			}
			expanded.WriteString(resolved)
			value = tail
		default:
			expanded.WriteByte('{')
			value = value[1:]
		}
		start = strings.Index(value, "{{")
	}
	expanded.WriteString(value)
	return expanded.String(), nil
}
