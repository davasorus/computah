package agent

import (
	"fmt"
	"strings"
)

// DiscoverModel checks the model server and resolves the model a run would
// use. apiKey is the credential to use for this probe; callers must not leave
// it in a global. An explicit model must appear in the server list.
func DiscoverModel(baseURL, configuredModel, apiKey string) (string, error) {
	old := runtimeAPIKey()
	setRuntimeAPIKey(apiKey)
	defer setRuntimeAPIKey(old)

	models, err := listModels(baseURL)
	if err != nil {
		return "", err
	}
	if len(models) == 0 {
		return "", fmt.Errorf("server reports no chat models")
	}
	want := strings.TrimSpace(configuredModel)
	if want == "" {
		return models[0], nil
	}
	for _, model := range models {
		if model == want {
			return want, nil
		}
	}
	return "", fmt.Errorf("configured model %q not found", want)
}
