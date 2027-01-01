package appconfig

import (
	"log/slog"
	"net/url"

	"saml.dev/gome-assistant/websocket"
)

// NewAppRequest contains the stripped-down configuration needed to
// instantiated an `App` in most situations.
//
// For full control over the `App` configuration, see `Config` and
// `NewAppFromConfig()`.
type NewAppRequest struct {
	// Required
	// URL is the base URL of the Home Assistant instance. Its path is
	// ignored, but the scheme and host are used to infer the
	// `RESTBaseURL` and `WebsocketURL`.
	URL string

	// Required
	// Auth token generated in Home Assistant. Used
	// to connect to the Websocket API.
	HAAuthToken string

	// Required
	// EntityID of the zone representing your home e.g. "zone.home".
	// Used to pull latitude/longitude from Home Assistant
	// to calculate sunset/sunrise times.
	HomeZoneEntityID string
}

// GuessConfig guesses and returns an `Config` to use based on the
// contents of `request`.
func (request NewAppRequest) GuessConfig() (Config, error) {
	if request.URL == "" || request.HAAuthToken == "" {
		slog.Error("URL and HAAuthToken are required arguments in NewAppRequest")
		return Config{}, ErrInvalidConfig
	}

	// Set default home zone if not provided
	if request.HomeZoneEntityID == "" {
		request.HomeZoneEntityID = "zone.home"
	}

	baseURL, err := url.Parse(request.URL)
	if err != nil {
		return Config{}, ErrInvalidConfig
	}

	if (baseURL.Scheme != "http" && baseURL.Scheme != "https") || baseURL.Host == "" {
		return Config{}, ErrInvalidConfig
	}

	return Config{
		RESTBaseURL:      guessRESTBaseURL(baseURL),
		WebsocketURL:     websocket.GuessWebsocketURL(baseURL),
		HAAuthToken:      request.HAAuthToken,
		HomeZoneEntityID: request.HomeZoneEntityID,
	}, nil
}

// guessRESTBaseURL guesses the Home Assistant REST API base URL based
// on the base URL of the Home Assistant instance. `baseURL.Path` is
// ignored, and `baseURL.Scheme` is changed to "http" or "https" based
// on its passed value. This approach doesn't always give the correct
// answer; it is more reliable to provide the correct REST API base
// URL directly.
func guessRESTBaseURL(baseURL *url.URL) string {
	u := *baseURL
	u.Path = "/api"
	if u.Scheme == "ws" {
		u.Scheme = "http"
	}
	if u.Scheme == "wss" {
		u.Scheme = "https"
	}
	return u.String()
}
