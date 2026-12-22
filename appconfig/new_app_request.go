package appconfig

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
