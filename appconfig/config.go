package appconfig

import (
	"errors"
)

var ErrInvalidConfig = errors.New("invalid configuration settings")

// Config contains the configuration that is necessary to instantiate
// an `App` directly. An instance of this type can be passed to
// `NewAppFromConfig()` to instantiate an `App`.
//
// See also `NewAppRequest` and `NewApp()`.
type Config struct {
	// Required
	// RESTBaseURL is the base URL to use to access the Home Assistant
	// REST API. It will typically look something like
	// `http://<host>:8123/api`.
	RESTBaseURL string

	// Required
	// WebsocketURL is the URL to make websocket connectinos to Home
	// Assistant. It will typically look something like
	// `ws://<host>:8123/api/websocket`.
	WebsocketURL string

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
