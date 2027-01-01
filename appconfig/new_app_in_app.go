package appconfig

import (
	"fmt"
	"os"
)

// InAppViaProxyConfig returns a `Config` that can be passed to
// `NewAppFromConfig()` when running within a [Home Assistant App]
// environment (formerly called an "Add-on"), using the proxy at
// `http://supervisor/core/api/`. It relies on the `SUPERVISOR_TOKEN`
// that is set in the app's environment by the supervisor. This
// requires `homeassistant_api: true` to be set in the App's
// `config.yaml` file.
//
// [Home Assistant App]: https://contributors.home-assistant.io/apps/
func InAppViaProxyConfig() (Config, error) {
	// If we are running in an App environment, then
	// `SUPERVISOR_TOKEN` should be set in the environment:
	token, ok := os.LookupEnv("SUPERVISOR_TOKEN")
	if !ok {
		return Config{}, fmt.Errorf(
			"SUPERVISOR_TOKEN is not set in the environment. " +
				"Make sure that 'config.yaml' includes 'homeassistant_api: true'.",
		)
	}

	// When `SUPERVISOR_TOKEN` is set, we're presumably running from
	// within a supervised container. In that case, there is a proxy
	// running at the following URIs:
	return Config{
		RESTBaseURL:      "http://supervisor/core/api/",
		WebsocketURL:     "ws://supervisor/core/api/websocket",
		HAAuthToken:      token,
		HomeZoneEntityID: "zone.home",
	}, nil
}
