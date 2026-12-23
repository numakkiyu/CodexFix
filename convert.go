package main

import (
	"bytes"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Convert only the verified leading developer-declared, non-namespaced function group.
// Tool calls and outputs are common Responses items. Never regenerate their IDs or payloads.
func convert(src []byte, to string) ([]byte, string, error) {
	x := gjson.ParseBytes(src)
	input := x.Get("input")
	if !input.IsArray() {
		return nil, "", unsupported
	}
	groups := 0
	for _, i := range input.Array() {
		if i.Get("type").String() == "additional_tools" {
			groups++
		}
	}
	tools := x.Get("tools")
	head := "on"
	switch to {
	case "standard":
		item := input.Get("0")
		if tools.Exists() || groups != 1 || item.Get("type").String() != "additional_tools" || item.Get("role").String() != "developer" || !only(item, "id type role tools") {
			return nil, "", unsupported
		}
		tools = item.Get("tools")
		head = "off"
	case "lite":
		if groups != 0 {
			return nil, "", unsupported
		}
	default:
		return nil, "", unsupported
	}
	if !tools.IsArray() || len(tools.Array()) == 0 {
		return nil, "", unsupported
	}
	names := map[string]bool{}
	for _, t := range tools.Array() {
		name := t.Get("name").String()
		if t.Get("type").String() != "function" || name == "" || names[name] || t.Get("namespace").Exists() {
			return nil, "", unsupported
		}
		names[name] = true
	}
	var d []byte
	var err error
	if to == "standard" {
		d, err = sjson.DeleteBytes(src, "input.0")
		if err == nil {
			d, err = sjson.SetRawBytes(d, "tools", []byte(tools.Raw))
		}
	} else {
		row := `{"type":"additional_tools","role":"developer","tools":` + tools.Raw + "}"
		rest := bytes.TrimSpace([]byte(input.Raw)[1:])
		if len(rest) > 0 && rest[0] != ']' {
			row += ","
		}
		d, err = sjson.DeleteBytes(src, "tools")
		if err == nil {
			d, err = sjson.SetRawBytes(d, "input", append([]byte("["+row), rest...))
		}
	}
	if err != nil || !gjson.ValidBytes(d) {
		return nil, "", unsupported
	}
	return d, head, nil
}
