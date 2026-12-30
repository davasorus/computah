package llm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// FirstModel returns the first non-embedding model the server reports.
func (c *Client) FirstModel() (string, error) {
	resp, err := c.get("/v1/models")
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if len(out.Data) == 0 {
		return "", fmt.Errorf("server reports no models loaded")
	}
	for _, m := range out.Data {
		if !strings.Contains(strings.ToLower(m.ID), "embed") {
			return m.ID, nil
		}
	}
	return "", fmt.Errorf("only embedding models loaded — load a chat model in LM Studio")
}

// ListModels returns every non-embedding model ID the server offers.
func (c *Client) ListModels() ([]string, error) {
	resp, err := c.get("/v1/models")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	var ids []string
	for _, m := range out.Data {
		if !strings.Contains(strings.ToLower(m.ID), "embed") {
			ids = append(ids, m.ID)
		}
	}
	return ids, nil
}

func (c *Client) get(path string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	c.SetAuth(req)
	return c.httpClient().Do(req)
}
