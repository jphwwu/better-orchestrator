package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// encoding/json otherwise accepts duplicate keys (including case variants)
// and lets a later value drop a requested check or a project boundary.
func (p *GuidePlan) UnmarshalJSON(data []byte) error {
	if !utf8.Valid(data) {
		return errors.New("guide plan must use UTF-8")
	}
	if err := checkJSONFields(json.NewDecoder(bytes.NewReader(data)), true); err != nil {
		return err
	}
	type plan GuidePlan
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode((*plan)(p))
}

var errDuplicateField = errors.New("duplicate JSON field")

func checkJSONFields(dec *json.Decoder, plan bool) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if token == nil && plan {
		return errors.New("omit optional guide fields instead of using null")
	}
	if token != json.Delim('{') && token != json.Delim('[') {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		if token == json.Delim('{') {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || plan && strings.Trim(name, "abcdefghijklmnopqrstuvwxyz_") != "" {
				return fmt.Errorf("duplicate or invalid plan field %q", name)
			}
			// Include aliases accepted by encoding/json, such as long s
			// and the Kelvin sign in case-insensitive ASCII field names.
			folded := strings.ToUpper(strings.ToLower(name))
			if seen[folded] {
				return errDuplicateField
			}
			seen[folded] = true
		}
		if err := checkJSONFields(dec, plan); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}
