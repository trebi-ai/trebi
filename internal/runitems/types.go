package runitems

import (
	"errors"
	"fmt"
)

// Kind is what an item is.
type Kind string

const (
	KindSkill       Kind = "skill"
	KindMCP         Kind = "mcp"
	KindInstruction Kind = "instruction"
)

type itemKey struct {
	kind Kind
	name string
}

// id is the item ID of the API. It holds no name, so it is safe in a path.
func (k itemKey) id() string {
	prefix := string(k.kind)
	if k.kind == KindInstruction {
		prefix = "ins"
	}
	return prefix + "_" + hashOf(string(k.kind), k.name)
}

// Login is the login state of a remote MCP server.
type Login string

const (
	LoginNone    Login = "none"
	LoginIn      Login = "in"
	LoginOut     Login = "out"
	LoginEnded   Login = "ended"
	LoginUnknown Login = "unknown"
)

// Origins of an item.
const (
	OriginMachine = "machine"
	OriginTrebi   = "trebi"
)

var (
	ErrNotFound  = errors.New("item not found")
	ErrInvalid   = errors.New("invalid")
	ErrLocked    = errors.New("this item does not allow the change")
	ErrNameTaken = errors.New("an item with this name exists")
	ErrChanged   = errors.New("the text changed after you read it")
	ErrNoLogin   = errors.New("this server needs no login")
	ErrDownload  = errors.New("the download did not work")
)

// FieldError is a bad value of one request field. It is ErrInvalid.
type FieldError struct{ Field, Message string }

func (e *FieldError) Error() string        { return e.Message }
func (e *FieldError) Is(target error) bool { return target == ErrInvalid }

func badField(field, format string, args ...any) error {
	return &FieldError{Field: field, Message: fmt.Sprintf(format, args...)}
}

// Item is one skill, MCP server, or instruction section that runs can get.
type Item struct {
	ID          string           `json:"id"`
	Kind        Kind             `json:"kind"`
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Origin      string           `json:"origin"`
	Source      string           `json:"source"`
	FoundIn     []string         `json:"found_in"`
	On          bool             `json:"on"`
	Exceptions  map[string]bool  `json:"exceptions"`
	OnHarnesses []string         `json:"on_harnesses"`
	RunsOn      string           `json:"runs_on"`
	Locked      bool             `json:"locked"`
	Kept        bool             `json:"kept"`
	New         bool             `json:"new"`
	Editable    bool             `json:"editable"`
	Removable   bool             `json:"removable"`
	MCP         *ItemMCP         `json:"mcp,omitempty"`
	Instruction *ItemInstruction `json:"instruction,omitempty"`
}

// ItemMCP is the server part of an item. Address never holds a key.
type ItemMCP struct {
	Transport string `json:"transport"` // stdio | http
	Address   string `json:"address"`
	HasKey    bool   `json:"has_key"`
	Login     Login  `json:"login"`
}

// ItemInstruction is the text part of an item.
type ItemInstruction struct {
	Lines int  `json:"lines"`
	Whole bool `json:"whole"`
}

// Detail is one item with its text and its places.
type Detail struct {
	Item
	Path     string    `json:"path,omitempty"`
	Text     string    `json:"text,omitempty"`
	Hash     string    `json:"hash,omitempty"`
	Variants []Variant `json:"variants"`
}

// Variant is the content of one item in some harnesses, when the harnesses
// hold different content.
type Variant struct {
	Harnesses []string `json:"harnesses"`
	Path      string   `json:"path"`
	Text      string   `json:"text,omitempty"`
	Address   string   `json:"address,omitempty"`
}

// Harness is one turned-on harness of the list.
type Harness struct {
	Name             string `json:"name"`
	Label            string `json:"label"`
	Base             string `json:"base"`
	Default          bool   `json:"default"`
	Instructions     string `json:"instructions"` // found | none | unsupported
	InstructionsPath string `json:"instructions_path,omitempty"`
	LoadsItself      []Kind `json:"loads_itself"`
}

// Attention counts what waits for a person.
type Attention struct {
	Review bool `json:"review"`
	Logins int  `json:"logins"`
	New    int  `json:"new"`
}

// List is all items of this machine and of Trebi.
type List struct {
	Items     []Item      `json:"items"`
	Harnesses []Harness   `json:"harnesses"`
	Reviewed  bool        `json:"reviewed"`
	Attention Attention   `json:"attention"`
	Errors    []ScanError `json:"errors"`
}

// Change sets which runs get one item. With Harness, On is the exception of
// this harness, and a nil On removes it. With no Harness, On is the choice
// for all, and a Exceptions that is not nil replaces all exceptions.
type Change struct {
	ID         string           `json:"id"`
	On         *bool            `json:"on,omitempty"`
	Harness    string           `json:"harness,omitempty"`
	Exceptions *map[string]bool `json:"exceptions,omitempty"`
}

// SetResult is the changed items, and the changes that bring back the state
// of before.
type SetResult struct {
	Items     []Item    `json:"items"`
	Undo      []Change  `json:"undo"`
	Attention Attention `json:"attention"`
}

// AddRequest is a new item of Trebi. Source is the folder or link of a
// skill, the address or command of a server, or the text of a section.
type AddRequest struct {
	Kind   Kind   `json:"kind"`
	Name   string `json:"name"`
	Source string `json:"source"`
}

// CopyResult is a copy that Trebi keeps, and the machine item that is now off.
type CopyResult struct {
	Copy     Detail `json:"copy"`
	Original Item   `json:"original"`
}
