package typed

import "encoding/json"

type request struct {
	Name string `json:"name"`
}

func decodeRequest(data []byte) (string, float64, error) {
	var req request
	if err := json.Unmarshal(data, &req); err != nil {
		return "", 0, err
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return "", 0, err
	}
	name, _ := raw["name"].(string)
	id, _ := raw["id"].(float64)
	if name == "" {
		name = req.Name
	}
	return name, id, nil
}

func typedOnly(data []byte) (request, error) {
	var req request
	err := json.Unmarshal(data, &req)
	return req, err
}
