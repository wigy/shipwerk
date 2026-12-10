package store

import "encoding/json"

func jsonText(v any) (string, error) {
	b, err := json.Marshal(v)
	if v == nil || string(b) == "null" {
		return "[]", err
	}
	return string(b), err
}

func parseJSONText(s string, v any) error {
	if s == "" {
		return nil
	}
	return json.Unmarshal([]byte(s), v)
}
