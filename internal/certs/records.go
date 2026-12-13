package certs

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

const (
	recordKey   = "certificates"
	stagePrefix = ".apc-cert-"
)

type caOwner struct {
	Paths       paths     `json:"paths"`
	Parents     [2]string `json:"parents"`
	Fingerprint [32]byte  `json:"sha256"`
}

type leafOwner struct {
	Service string `json:"service"`
	Role    int    `json:"role"`
	Parent  string `json:"parent"`
}

type ownership struct {
	CA      *caOwner             `json:"ca,omitempty"`
	Leaves  map[string]paths     `json:"leaves,omitempty"`
	Outputs map[string]leafOwner `json:"outputs,omitempty"`
}

func (o *ownership) recordLeaf(p publication) {
	if o.Leaves == nil {
		o.Leaves = make(map[string]paths)
	}
	if o.Outputs == nil {
		o.Outputs = make(map[string]leafOwner)
	}
	for role, file := range p.Files {
		previous := o.Outputs[file.Path]
		// A reused path invalidates the former Service's active pair.
		if previous.Service != p.Service && o.Leaves[previous.Service].contains(file.Path) {
			delete(o.Leaves, previous.Service)
		}
		o.Outputs[file.Path] = leafOwner{Service: p.Service, Role: role, Parent: file.Parent}
	}
	o.Leaves[p.Service] = p.paths()
}

type publication struct {
	Service string    `json:"service,omitempty"`
	Files   [2]update `json:"files"`
}

type update struct {
	Path   string `json:"path"`
	Parent string `json:"parent"`
	Stage  string `json:"stage"`
	Old    *stamp `json:"old,omitempty"`
	New    stamp  `json:"new"`
}

func (p publication) paths() paths {
	return paths{p.Files[certRole].Path, p.Files[keyRole].Path}
}

func (w *workflow) loadRecords() (*publication, error) {
	if raw, ok := w.records.Ownership[recordKey]; ok {
		if err := json.Unmarshal(raw, &w.owners); err != nil || string(raw) == "null" {
			return nil, errors.New("invalid certificate ownership record")
		}
	}
	if ca := w.owners.CA; ca != nil && (!validPair(ca.Paths) || ca.Parents[certRole] == "" ||
		ca.Parents[keyRole] == "" || ca.Fingerprint == [32]byte{}) {
		return nil, errors.New("invalid CA ownership record")
	}
	for path, entry := range w.owners.Outputs {
		if !validPath(path) || entry.Service == "" || entry.Parent == "" || (entry.Role != certRole && entry.Role != keyRole) {
			return nil, errors.New("invalid leaf output ownership record")
		}
	}
	for service, pair := range w.owners.Leaves {
		if !validPair(pair) {
			return nil, errors.New("invalid active leaf paths")
		}
		for role, path := range pair {
			owner, exists := w.owners.Outputs[path]
			if !exists || owner.Service != service || owner.Role != role {
				return nil, errors.New("active leaf paths do not match output ownership records")
			}
		}
	}
	raw, ok := w.records.Recovery[recordKey]
	if !ok {
		return nil, nil
	}
	var pending publication
	if err := json.Unmarshal(raw, &pending); err != nil {
		return nil, errors.New("invalid certificate recovery record")
	}
	if err := w.checkPublication(pending); err != nil {
		return nil, err
	}
	return &pending, nil
}

func (w *workflow) checkPublication(p publication) error {
	pair := p.paths()
	if !validPair(pair) {
		return errors.New("invalid certificate recovery paths")
	}
	if p.Service == "" && (pair != w.root || w.owners.CA != nil || p.Files[certRole].Old != nil || p.Files[keyRole].Old != nil) {
		return errors.New("CA recovery record conflicts with project ownership or CA paths")
	}
	outputNames := paths{filepath.Base(pair[certRole]), filepath.Base(pair[keyRole])}
	for role, f := range p.Files {
		if !validStageName(f.Stage) || f.Parent == "" || f.New.ID == "" || (role == keyRole && !f.New.Private) ||
			outputNames.contains(f.Stage) || p.Files[certRole].Stage == p.Files[keyRole].Stage {
			return errors.New("invalid staged certificate recovery record")
		}
		if p.Service != "" {
			if w.root.contains(f.Path) {
				return errors.New("leaf recovery path conflicts with the project CA")
			}
			if f.Old != nil {
				if err := w.checkOwner(f.Path, p.Service, role, f.Parent); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validStageName(name string) bool {
	token, ok := strings.CutPrefix(name, stagePrefix)
	if !ok || len(token) < 26 {
		return false
	}
	return !strings.ContainsFunc(token, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= '2' && r <= '7')
	})
}

func validPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && filepath.Dir(path) != path
}

func validPair(pair paths) bool {
	return validPath(pair[certRole]) && validPath(pair[keyRole]) && pair[certRole] != pair[keyRole]
}

func (w *workflow) checkOwner(path, service string, role int, parent string) error {
	owner, ok := w.owners.Outputs[path]
	if !ok || owner != (leafOwner{Service: service, Role: role, Parent: parent}) {
		return fmt.Errorf("certificate ownership conflict at %q for Service %q. Move the file aside or choose a different output path", path, service)
	}
	return nil
}

func setRecord(records *map[string]json.RawMessage, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if *records == nil {
		*records = make(map[string]json.RawMessage)
	}
	(*records)[recordKey] = data
	return nil
}
