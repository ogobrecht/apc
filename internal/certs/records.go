package certs

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/ogobrecht/apc/internal/projectstate"
)

const (
	recordKey   = "certificates"
	stagePrefix = ".apc-cert-"
)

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

func (p publication) isRoot() bool {
	return p.Service == ""
}

func (p publication) paths() paths {
	return paths{p.Files[certRole].Path, p.Files[keyRole].Path}
}

func (w *workflow) recordLeafPaths(service string, outputs paths) error {
	if w.leaves == nil {
		w.leaves = make(map[string]paths)
	}
	w.leaves[service] = outputs
	return setRecord(&w.records.Ownership, w.leaves)
}

func (w *workflow) loadRecords() (*publication, error) {
	if raw, ok := w.records.Ownership[recordKey]; ok {
		if err := json.Unmarshal(raw, &w.leaves); err != nil || w.leaves == nil {
			return nil, errors.New("invalid certificate path record")
		}
		for service, pair := range w.leaves {
			if service == "" || !validPair(pair) {
				return nil, errors.New("invalid recorded leaf paths")
			}
		}
	}
	return loadPublication(w.records, w.root)
}

func readPublication(dir string, root paths) (*publication, error) {
	snapshot, err := projectstate.Read(dir)
	if errors.Is(err, projectstate.ErrMissing) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return loadPublication(snapshot.Records, root)
}

func loadPublication(records projectstate.Records, root paths) (*publication, error) {
	raw, ok := records.Recovery[recordKey]
	if !ok {
		return nil, nil
	}
	var pending publication
	if err := json.Unmarshal(raw, &pending); err != nil {
		return nil, errors.New("invalid certificate recovery record")
	}
	if err := pending.validate(root); err != nil {
		return nil, err
	}
	return &pending, nil
}

func (p publication) validate(root paths) error {
	pair := p.paths()
	if !validPair(pair) {
		return errors.New("invalid certificate recovery paths")
	}
	if p.isRoot() && (pair != root || p.Files[certRole].Old != nil || p.Files[keyRole].Old != nil) {
		return errors.New("CA recovery record conflicts with project CA paths")
	}
	if p.Files[certRole].Stage == p.Files[keyRole].Stage {
		return errors.New("invalid staged certificate recovery record")
	}
	outputNames := paths{filepath.Base(pair[certRole]), filepath.Base(pair[keyRole])}
	for role, f := range p.Files {
		if !validStageName(f.Stage) || f.Parent == "" || f.New.ID == "" || (role == keyRole && !f.New.Private) ||
			outputNames.contains(f.Stage) {
			return errors.New("invalid staged certificate recovery record")
		}
		if !p.isRoot() && root.contains(f.Path) {
			return errors.New("leaf recovery path conflicts with the project CA")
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
