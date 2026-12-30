package agent

import (
	"context"

	"github.com/davasorus/computah/internal/llm"
)

// EmbedTexts calls the active server's embeddings endpoint through the same
// authenticated client used for chat and model discovery.
func EmbedTexts(ctx context.Context, baseURL, model string, texts []string) ([][]float32, error) {
	rt := RuntimeFromContext(ctx)
	key := ""
	if rt != nil {
		key = rt.APIKey()
	}
	client := &llm.Client{BaseURL: baseURL, APIKey: key, HTTPClient: httpClient}
	return client.Embed(ctx, model, texts)
}
