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
	if err := checkGuideKeys(json.NewDecoder(bytes.NewReader(data))); err != nil {
		return err
	}
	type plan GuidePlan
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode((*plan)(p))
}

func checkGuideKeys(dec *json.Decoder) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if token == nil {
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
			if !ok || seen[name] || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz_") != "" {
				return fmt.Errorf("duplicate or invalid plan field %q", name)
			}
			seen[name] = true
		}
		if err := checkGuideKeys(dec); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}
