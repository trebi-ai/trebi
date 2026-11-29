package fakeadapter

import (
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/trebi-ai/trebi/internal/connectors/protocol"
)

// VaultItem is one item of the sandbox vault. A field named "" holds the
// value of an item that has no named fields.
type VaultItem struct {
	Folder string            `json:"folder,omitempty"`
	Name   string            `json:"name"`
	Fields map[string]string `json:"fields"`
}

// Limits of secrets/list.
const (
	defaultVaultLimit = 25
	maxVaultLimit     = 100
)

// ref is the adapter-owned ref of the item.
func (v VaultItem) ref() string {
	if v.Folder == "" {
		return v.Name
	}
	return v.Folder + "/" + v.Name
}

// item is the wire form of the item. It holds no value.
func (v VaultItem) item() protocol.SecretItem {
	it := protocol.SecretItem{Ref: v.ref(), Name: v.Name, Folder: v.Folder}
	for f := range v.Fields {
		if f != "" {
			it.Fields = append(it.Fields, f)
		}
	}
	sort.Strings(it.Fields)
	return it
}

// inFolder reports whether the item is in folder or below it.
func (v VaultItem) inFolder(folder string) bool {
	return v.Folder == folder || strings.HasPrefix(v.Folder, folder+"/")
}

// splitRef splits "Folder/Item#field" into the item ref and the field.
func splitRef(ref string) (item, field string) {
	item, field, _ = strings.Cut(ref, "#")
	return item, field
}

func (s *Sandbox) vaultItem(ref string) (*VaultItem, string) {
	base, field := splitRef(ref)
	i := slices.IndexFunc(s.Vault, func(v VaultItem) bool { return v.ref() == base })
	if i < 0 {
		return nil, field
	}
	return &s.Vault[i], field
}

// secrets answers the secrets methods from the in-memory vault.
func (s *Sandbox) secrets(m protocol.Message) (any, *protocol.Error) {
	if s.Locked {
		return nil, protocol.NewError(protocol.CodeAuthRequired, "the vault is locked")
	}
	switch m.Method {
	case protocol.MethodSecretsResolve:
		var p protocol.SecretsResolveParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, protocol.NewError(protocol.CodeInvalid, err.Error())
		}
		return s.resolveSecrets(p), nil
	case protocol.MethodSecretsList:
		var p protocol.SecretsListParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, protocol.NewError(protocol.CodeInvalid, err.Error())
		}
		return s.listSecrets(p)
	case protocol.MethodSecretsSet:
		var p protocol.SecretsSetParams
		if err := json.Unmarshal(m.Params, &p); err != nil || p.Name == "" {
			return nil, protocol.NewError(protocol.CodeInvalid, "name is required")
		}
		return s.setSecret(p), nil
	case protocol.MethodSecretsUpdate:
		var p protocol.SecretsUpdateParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, protocol.NewError(protocol.CodeInvalid, err.Error())
		}
		it, field := s.vaultItem(p.Ref)
		if it == nil {
			return nil, protocol.NewError(protocol.CodeNotFound, "unknown ref")
		}
		if _, ok := it.Fields[field]; !ok {
			return nil, protocol.NewError(protocol.CodeNotFound, "unknown field")
		}
		it.Fields[field] = p.Value
		return it.item(), nil
	case protocol.MethodSecretsDelete:
		var p protocol.SecretsDeleteParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, protocol.NewError(protocol.CodeInvalid, err.Error())
		}
		return s.deleteSecret(p.Ref)
	}
	return nil, protocol.NewError(protocol.CodeUnsupported, m.Method)
}

func (s *Sandbox) resolveSecrets(p protocol.SecretsResolveParams) protocol.SecretsResolveResult {
	res := protocol.SecretsResolveResult{Values: map[string]string{}}
	for _, ref := range p.Refs {
		it, field := s.vaultItem(ref)
		if it == nil {
			res.Missing = append(res.Missing, ref)
			continue
		}
		v, ok := it.Fields[field]
		if !ok {
			res.Missing = append(res.Missing, ref)
			continue
		}
		res.Values[ref] = v
		if s.has(FaultLeakSecret) {
			s.logErr("resolved " + v)
		}
	}
	return res
}

func (s *Sandbox) listSecrets(p protocol.SecretsListParams) (any, *protocol.Error) {
	limit := p.Limit
	if limit <= 0 {
		limit = defaultVaultLimit
	}
	if !s.has(FaultIgnoreLimit) {
		limit = min(limit, maxVaultLimit)
	} else {
		limit = len(s.Vault)
	}
	offset := 0
	if p.Page != "" {
		n, err := strconv.Atoi(p.Page)
		if err != nil || n < 0 {
			return nil, protocol.NewError(protocol.CodeInvalid, "bad page token")
		}
		offset = n
	}
	var match []protocol.SecretItem
	query := strings.ToLower(p.Query)
	for _, v := range s.Vault {
		switch {
		case !strings.Contains(strings.ToLower(v.Name), query):
		case p.Folder != "" && !v.inFolder(p.Folder):
		case len(p.Folders) > 0 && !slices.ContainsFunc(p.Folders, v.inFolder):
		default:
			match = append(match, v.item())
		}
	}
	sort.Slice(match, func(i, j int) bool { return match[i].Ref < match[j].Ref })
	page := protocol.SecretsPage{Items: []protocol.SecretItem{}, Total: len(match)}
	if offset < len(match) {
		end := min(offset+limit, len(match))
		page.Items = match[offset:end]
		if end < len(match) {
			page.Next = strconv.Itoa(end)
		}
	}
	return page, nil
}

func (s *Sandbox) setSecret(p protocol.SecretsSetParams) protocol.SecretItem {
	it, _ := s.vaultItem(VaultItem{Folder: p.Folder, Name: p.Name}.ref())
	if it == nil {
		s.Vault = append(s.Vault, VaultItem{Folder: p.Folder, Name: p.Name, Fields: map[string]string{}})
		it = &s.Vault[len(s.Vault)-1]
	}
	it.Fields[p.Field] = p.Value
	return it.item()
}

// deleteSecret removes one field of an item, or the whole item when the
// ref names no field.
func (s *Sandbox) deleteSecret(ref string) (any, *protocol.Error) {
	it, field := s.vaultItem(ref)
	if it == nil {
		return nil, protocol.NewError(protocol.CodeNotFound, "unknown ref")
	}
	if strings.Contains(ref, "#") {
		if _, ok := it.Fields[field]; !ok {
			return nil, protocol.NewError(protocol.CodeNotFound, "unknown field")
		}
		delete(it.Fields, field)
		if len(it.Fields) > 0 {
			return protocol.Empty{}, nil
		}
	}
	base, _ := splitRef(ref)
	s.Vault = slices.DeleteFunc(s.Vault, func(v VaultItem) bool { return v.ref() == base })
	return protocol.Empty{}, nil
}
