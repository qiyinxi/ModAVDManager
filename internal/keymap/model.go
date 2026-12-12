package keymap

import (
	"bytes"
	"encoding/json"
	"io"
)

const (
	SchemaVersion  = 1
	ExchangeFormat = "modavd-keymap"
	MaxBytes       = 8 << 20
	MaxRevision    = (1 << 53) - 1
	maxProfiles    = 128
	maxBindings    = 256
	maxName        = 128
)

const ldPlayerJoystickAction = "ldPlayerJoystick"

// Document holds the settings requested by the user. The emulator tracks
// the revision it has actually applied separately.
type Document struct {
	SchemaVersion     int                `json:"schemaVersion"`
	Revision          int64              `json:"revision"`
	ActiveProfileID   string             `json:"activeProfileId"`
	Enabled           bool               `json:"enabled"`
	ShowHints         bool               `json:"showHints"`
	HintOpacity       float64            `json:"hintOpacity"`
	Profiles          []Profile          `json:"profiles"`
	ReplacementBackup *ReplacementBackup `json:"replacementBackup,omitempty"`
}

type ReplacementBackup struct {
	Profile          Profile `json:"profile"`
	ReplacedRevision int64   `json:"replacedRevision"`
	Enabled          *bool   `json:"enabled,omitempty"`
}

type Exchange struct {
	Format        string    `json:"format"`
	SchemaVersion int       `json:"schemaVersion"`
	Profiles      []Profile `json:"profiles"`
}

type Profile struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	Application  *Application  `json:"application,omitempty"`
	Viewport     Viewport      `json:"viewport"`
	Bindings     []Binding     `json:"bindings"`
	VendorOrigin *VendorOrigin `json:"vendorOrigin,omitempty"`
}

type Application struct {
	PackageName string `json:"packageName"`
}

type Viewport struct {
	DisplayID int `json:"displayId"`
	Width     int `json:"width"`
	Height    int `json:"height"`
	Rotation  int `json:"rotation"`
}

type Binding struct {
	ID      string  `json:"id"`
	Trigger Trigger `json:"trigger"`
	Action  Action  `json:"action"`
}

type Trigger struct {
	Type      string   `json:"type"`
	Device    string   `json:"device,omitempty"`
	Code      string   `json:"code,omitempty"`
	Modifiers []string `json:"modifiers,omitempty"`
	Key       string   `json:"key,omitempty"`
	Mode      string   `json:"mode,omitempty"`
	Up        string   `json:"up,omitempty"`
	Down      string   `json:"down,omitempty"`
	Left      string   `json:"left,omitempty"`
	Right     string   `json:"right,omitempty"`
}

type Action struct {
	Type       string    `json:"type"`
	Point      []float64 `json:"point,omitempty"`
	From       []float64 `json:"from,omitempty"`
	To         []float64 `json:"to,omitempty"`
	Center     []float64 `json:"center,omitempty"`
	Radius     float64   `json:"radius,omitempty"`
	DurationMS int       `json:"durationMs,omitempty"`
	Key        string    `json:"key,omitempty"`
	Steps      []Step    `json:"steps,omitempty"`
}

type Step struct {
	Type       string    `json:"type"`
	Point      []float64 `json:"point,omitempty"`
	DurationMS int       `json:"durationMs"`
}

func emptyDocument() Document {
	return Document{SchemaVersion: SchemaVersion, HintOpacity: 0.75, Profiles: []Profile{}}
}

func DecodeDocument(r io.Reader) (Document, error) {
	return decodeDocument(r, false)
}

// DecodeDraft reads a save request. Backup metadata is owned by the store.
func DecodeDraft(r io.Reader) (Document, error) {
	return decodeDocument(r, true)
}

func decodeDocument(r io.Reader, draft bool) (Document, error) {
	d := emptyDocument()
	// Required zero-valued fields must be present even in the first revision.
	wire := struct {
		*Document
		Revision        *int64          `json:"revision"`
		ActiveProfileID *string         `json:"activeProfileId"`
		Enabled         *bool           `json:"enabled"`
		Backup          json.RawMessage `json:"replacementBackup"`
	}{Document: &d}
	d.SchemaVersion = 0
	d.Profiles = nil
	if err := decode(r, &wire); err != nil {
		return Document{}, err
	}
	if wire.Revision == nil || wire.ActiveProfileID == nil || wire.Enabled == nil {
		return Document{}, invalid("revision, activeProfileId, enabled", "缺少实例方案的必填字段")
	}
	d.Revision, d.ActiveProfileID, d.Enabled = *wire.Revision, *wire.ActiveProfileID, *wire.Enabled
	if !draft && len(wire.Backup) > 0 {
		if err := decode(bytes.NewReader(wire.Backup), &d.ReplacementBackup); err != nil {
			return Document{}, err
		}
	}
	if err := d.validate(); err != nil {
		return Document{}, err
	}
	return d, nil
}

func DecodeExchange(r io.Reader) (Exchange, error) {
	var e Exchange
	if err := decode(r, &e); err != nil {
		return Exchange{}, err
	}
	if e.Format != ExchangeFormat {
		return Exchange{}, invalid("format", "不是 ModAVD 原生方案文件")
	}
	if e.SchemaVersion != SchemaVersion {
		return Exchange{}, invalid("schemaVersion", "不支持此按键映射格式版本")
	}
	if len(e.Profiles) == 0 {
		return Exchange{}, invalid("profiles", "交换文件需要至少一套方案")
	}
	if err := validateProfiles(e.Profiles, false); err != nil {
		return Exchange{}, err
	}
	return e, nil
}
