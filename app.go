package gomeassistant

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golang-module/carbon"
	sunriseLib "github.com/nathan-osman/go-sunrise"

	"saml.dev/gome-assistant/appconfig"
	"saml.dev/gome-assistant/internal"
	"saml.dev/gome-assistant/internal/http"
	"saml.dev/gome-assistant/internal/metrics"
	"saml.dev/gome-assistant/websocket"
)

var ErrInvalidArgs = errors.New("invalid arguments provided")

// ErrConfigurationFrozen is returned when metrics or web UI configuration is
// changed after the first call to Start. It is also used as the panic value
// when an automation is registered after a metrics-enabled app has started.
var ErrConfigurationFrozen = errors.New("app configuration is frozen")

// ErrAppClosed is returned when Start is called after Cleanup, or when Cleanup
// was called before the application had a chance to start.
var ErrAppClosed = errors.New("app is closed")

// ErrAppNotRunning is returned when an operation requires an active session
// but Start has not acquired a connection (or has already released it).
var ErrAppNotRunning = errors.New("app is not running")

// ErrConnectionClosed is returned when a connection terminates without
// recording a more specific terminal error.
var ErrConnectionClosed = errors.New("websocket connection is closed")

// scheduledAction represents an action that can schedule and run
// itself, perhaps repeatedly.
type scheduledAction interface {
	run(ctx context.Context, app *App)
}

type App struct {
	closed  atomic.Bool
	workers sync.WaitGroup

	workerAdmissionMu     sync.Mutex
	workerAdmissionClosed bool
	lifecycleMu           sync.RWMutex

	configurationMu     sync.Mutex
	configurationFrozen bool
	registryFrozen      bool
	metricsDatabasePath string
	webUIAddress        string
	catalog             []automationDefinition
	catalogErr          error

	metricsMu      sync.Mutex
	metricsRuntime *metricsRuntime
	metricsOrigin  atomic.Pointer[metricsSession]

	statusMu sync.RWMutex
	status   runtimeStatus

	ctx context.Context
	run atomic.Pointer[runCancellation]

	websocketURL     string
	authToken        string
	homeZoneEntityID string

	// Wraps the ws connection with added mutex locking
	conn *websocket.Conn

	httpClient *http.HttpClient

	service *Service
	state   *StateImpl

	scheduledActions   []scheduledAction
	scheduleCount      int
	entityListeners    map[string][]*EntityListener
	entitySubscription websocket.Subscription
	eventListeners     map[string][]*EventListener
}

// runCancellation is published before Start begins startup work so Cleanup can
// always cancel a Start call that has passed its initial closed check.
type runCancellation struct {
	cancel context.CancelFunc
}

// activeConn returns the connection owned by the current Start call.
func (app *App) activeConn() (*websocket.Conn, error) {
	if app.closed.Load() {
		return nil, ErrAppClosed
	}
	app.lifecycleMu.RLock()
	defer app.lifecycleMu.RUnlock()
	if app.conn == nil {
		return nil, ErrAppNotRunning
	}
	return app.conn, nil
}

// DurationString represents a duration, such as "2s" or "24h".
// See https://pkg.go.dev/time#ParseDuration for all valid time units.
type DurationString string

// TimeString is a 24-hr format time "HH:MM" such as "07:30".
type TimeString string

type timeRange struct {
	start time.Time
	end   time.Time
}

// NewAppFromConfig validates `config` and returns an inert
// application that you can use to register schedules and listeners.
func NewAppFromConfig(ctx context.Context, config appconfig.Config) (*App, error) {
	if config.RESTBaseURL == "" ||
		config.WebsocketURL == "" ||
		config.HAAuthToken == "" {
		slog.Error(
			"RESTBaseURL, WebsocketURL, and HAAuthToken " +
				"are required arguments to NewAppFromConfig",
		)
		return nil, ErrInvalidArgs
	}

	// Set default home zone if not provided
	if config.HomeZoneEntityID == "" {
		config.HomeZoneEntityID = "zone.home"
	}

	httpClient := http.NewHttpClient(config.RESTBaseURL, config.HAAuthToken)
	state := newState(httpClient)

	app := App{
		websocketURL:     config.WebsocketURL,
		authToken:        config.HAAuthToken,
		homeZoneEntityID: config.HomeZoneEntityID,
		httpClient:       httpClient,
		state:            state,
		entityListeners:  map[string][]*EntityListener{},
		eventListeners:   map[string][]*EventListener{},
	}

	app.service = newService(&app)

	return &app, nil
}

// NewApp validates `request` and returns an inert application that
// you can use to register schedules and listeners.
func NewApp(ctx context.Context, request appconfig.NewAppRequest) (*App, error) {
	if ctx == nil || request.URL == "" || request.HAAuthToken == "" {
		slog.Error("URL and HAAuthToken are required arguments in NewAppRequest")
		return nil, ErrInvalidArgs
	}

	// Set default home zone if not provided
	if request.HomeZoneEntityID == "" {
		request.HomeZoneEntityID = "zone.home"
	}

	baseURL, err := url.Parse(request.URL)
	if err != nil {
		return nil, ErrInvalidArgs
	}

	if (baseURL.Scheme != "http" && baseURL.Scheme != "https") || baseURL.Host == "" {
		return nil, ErrInvalidArgs
	}

	config := appconfig.Config{
		RESTBaseURL:      guessRESTBaseURL(baseURL),
		WebsocketURL:     websocket.GuessWebsocketURL(baseURL),
		HAAuthToken:      request.HAAuthToken,
		HomeZoneEntityID: request.HomeZoneEntityID,
	}

	return NewAppFromConfig(ctx, config)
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

// Cleanup permanently closes the app and asks the current Start call to stop.
// Start owns connection cleanup and waits for application-owned goroutines
// before returning.
func (app *App) Cleanup() {
	if app.closed.Swap(true) {
		return
	}
	if run := app.run.Load(); run != nil {
		run.cancel()
		return
	}
	app.closeMetricsRuntime(nil)
	app.markPermanentlyClosed()
}

func (app *App) RegisterSchedules(schedules ...DailySchedule) {
	app.configurationMu.Lock()
	defer app.configurationMu.Unlock()
	app.requireRegistrationOpen()

	for _, s := range schedules {
		// Keep scheduler state internal: registrations take values, and workers
		// advance this dedicated copy across Start sessions.
		schedule := new(DailySchedule)
		*schedule = s

		// Solar schedules depend on the home-zone coordinates loaded by Start.
		// Keep registration network-free and initialize them after that load.
		if schedule.isSunrise || schedule.isSunset {
			app.scheduledActions = append(app.scheduledActions, schedule)
			app.scheduleCount++
			continue
		}

		now := carbon.Now()
		startTime := carbon.Now().SetTimeMilli(schedule.hour, schedule.minute, 0, 0)

		// advance first scheduled time by frequency until it is in the future
		if startTime.Lt(now) {
			startTime = startTime.AddDay()
		}

		schedule.nextRunTime = startTime.Carbon2Time()
		app.scheduledActions = append(app.scheduledActions, schedule)
		app.scheduleCount++
	}
}

func (app *App) RegisterIntervals(intervals ...Interval) {
	app.configurationMu.Lock()
	defer app.configurationMu.Unlock()
	app.requireRegistrationOpen()

	for _, i := range intervals {
		// Keep scheduler state internal: registrations take values, and workers
		// advance this dedicated copy across Start sessions.
		interval := new(Interval)
		*interval = i

		if interval.frequency == 0 {
			slog.Error("A schedule must use either set frequency via Every()")
			panic(ErrInvalidArgs)
		}

		interval.nextRunTime = internal.ParseTime(string(interval.startTime)).Carbon2Time()
		now := time.Now()
		for interval.nextRunTime.Before(now) {
			interval.nextRunTime = interval.nextRunTime.Add(interval.frequency)
		}
		app.scheduledActions = append(app.scheduledActions, interval)
	}
}

func (app *App) registerEntityListener(etl EntityListener) {
	if etl.delay != 0 && etl.toState == "" {
		slog.Error("EntityListener error: you have to use ToState() when using Duration()")
		panic(ErrInvalidArgs)
	}

	for _, entity := range etl.entityIDs {
		app.entityListeners[entity] = append(app.entityListeners[entity], &etl)
	}
}

func (app *App) RegisterEntityListeners(etls ...EntityListener) {
	app.configurationMu.Lock()
	defer app.configurationMu.Unlock()
	app.requireRegistrationOpen()

	for _, etl := range etls {
		app.registerEntityListener(etl)
	}
}

func (app *App) registerEventListener(evl EventListener) {
	for _, eventType := range evl.eventTypes {
		app.eventListeners[eventType] = append(app.eventListeners[eventType], &evl)
	}
}

func (app *App) RegisterEventListeners(evls ...EventListener) {
	app.configurationMu.Lock()
	defer app.configurationMu.Unlock()
	app.requireRegistrationOpen()

	for _, evl := range evls {
		app.registerEventListener(evl)
	}
}

func getSunriseSunset(s *StateImpl, sunrise bool, dateToUse carbon.Carbon, offset ...DurationString) carbon.Carbon {
	date := dateToUse.Carbon2Time()
	rise, set := sunriseLib.SunriseSunset(s.latitude, s.longitude, date.Year(), date.Month(), date.Day())
	rise, set = rise.Local(), set.Local()

	val := set
	printString := "Sunset"
	if sunrise {
		val = rise
		printString = "Sunrise"
	}

	setOrRiseToday := carbon.Parse(val.String())

	var t time.Duration
	var err error
	if len(offset) == 1 {
		t, err = time.ParseDuration(string(offset[0]))
		if err != nil {
			parsingErr := fmt.Errorf("could not parse offset passed to %s: \"%s\": %w", printString, offset[0], err)
			slog.Error(parsingErr.Error())
			panic(parsingErr)
		}
	}

	// add offset if set, this code works for negative values too
	if t.Microseconds() != 0 {
		setOrRiseToday = setOrRiseToday.AddMinutes(int(t.Minutes()))
	}

	return setOrRiseToday
}

func getNextSunRiseOrSet(app *App, sunrise bool, offset ...DurationString) carbon.Carbon {
	sunriseOrSunset := getSunriseSunset(app.state, sunrise, carbon.Now(), offset...)
	if sunriseOrSunset.Lt(carbon.Now()) {
		// if we're past today's sunset or sunrise (accounting for offset) then get tomorrows
		// as that's the next time the schedule will run
		sunriseOrSunset = getSunriseSunset(app.state, sunrise, carbon.Tomorrow(), offset...)
	}
	return sunriseOrSunset
}

func (app *App) initializeSolarSchedules() {
	for _, action := range app.scheduledActions {
		schedule, ok := action.(*DailySchedule)
		if !ok || (!schedule.isSunrise && !schedule.isSunset) {
			continue
		}
		schedule.nextRunTime = getNextSunRiseOrSet(app, schedule.isSunrise, schedule.sunOffset).Carbon2Time()
		app.updateCatalogNextDue(schedule.automationKey, schedule.nextRunTime)
	}
}

// Start owns one Home Assistant connection and blocks until the context is
// canceled or the session ends. It does not retry; callers decide whether and
// when to call Start again. Start calls must not overlap.
func (app *App) Start(ctx context.Context) (returnErr error) {
	if err := app.freezeConfiguration(); err != nil {
		return err
	}
	if ctx == nil {
		return ErrInvalidArgs
	}

	if app.closed.Load() {
		return ErrAppClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	run := &runCancellation{cancel: cancel}
	app.run.Store(run)
	if app.closed.Load() {
		cancel()
	}
	app.beginWorkerAdmission()
	app.setSessionContext(runCtx)
	app.markSessionStarting()

	var metricsSession *metricsSession
	ready := false

	defer func() {
		contextWasDone := runCtx.Err() != nil
		cancel()
		if conn := app.connection(); conn != nil {
			_ = conn.Close()
		}
		app.endWorkerAdmission()
		app.workers.Wait()
		app.finishMetricsSession(metricsSession, ready, contextWasDone, returnErr)
		app.metricsOrigin.CompareAndSwap(metricsSession, nil)
		app.setConnection(nil)
		app.markSessionFinished(returnErr)
		if app.closed.Load() {
			// Cleanup may race a later Start before it acquires a session. In
			// that case finishMetricsSession has no session through which to
			// close a runtime promoted by an earlier Start.
			if metricsSession == nil {
				app.closeMetricsRuntime(nil)
			}
			app.markPermanentlyClosed()
		}
		app.run.CompareAndSwap(run, nil)
	}()

	if err := runCtx.Err(); err != nil {
		return err
	}
	metricsSession, returnErr = app.beginMetricsSession()
	if returnErr != nil {
		return returnErr
	}
	if metricsSession != nil {
		app.metricsOrigin.Store(metricsSession)
		metricsSession.record(metrics.EventSessionStarting, metrics.SessionStartingPayload{
			WebUIEnabled: app.webUIAddress != "",
		})
	}
	if err := runCtx.Err(); err != nil {
		return err
	}

	slog.Info("Starting", "schedules", app.scheduleCount)
	slog.Info("Starting", "entity listeners", len(app.entityListeners))
	slog.Info("Starting", "event listeners", len(app.eventListeners))

	conn, err := websocket.NewConnFromURL(runCtx, app.websocketURL, app.authToken)
	if err != nil {
		if runErr := runCtx.Err(); runErr != nil {
			return runErr
		}
		return err
	}
	app.setConnection(conn)
	app.markConnected()

	if err := app.state.loadHomeZone(runCtx, app.homeZoneEntityID); err != nil {
		if runErr := runCtx.Err(); runErr != nil {
			return runErr
		}
		return err
	}
	app.initializeSolarSchedules()
	if err := app.subscribeSession(conn); err != nil {
		if runErr := runCtx.Err(); runErr != nil {
			return runErr
		}
		return err
	}
	if !app.goTracked(func() { app.runScheduledActions(runCtx) }) {
		if err := runCtx.Err(); err != nil {
			return err
		}
		return context.Canceled
	}
	app.runStartupCallbacks(runCtx)
	if err := runCtx.Err(); err != nil {
		return err
	}
	if metricsSession != nil {
		metricsSession.record(metrics.EventSessionReady, metrics.EmptyPayload{})
		app.promoteMetricsRuntime(metricsSession.runtime)
	}
	ready = true
	app.markSessionReady()
	returnErr = conn.Run(runCtx)
	return returnErr
}

func (app *App) subscribeSession(conn *websocket.Conn) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("subscribe during startup: %v", recovered)
		}
	}()

	// subscribe to state_changed events
	app.entitySubscription = conn.SubscribeToStateChangedEvents(
		func(msg websocket.Message) {
			app.goTracked(func() { app.callEntityListeners(msg.Raw) })
		},
	)

	eventTypes := make([]string, 0, len(app.eventListeners))
	for eventType := range app.eventListeners {
		eventTypes = append(eventTypes, eventType)
	}
	for _, eventType := range eventTypes {
		conn.SubscribeToEventType(eventType, func(msg websocket.Message) {
			if msg.Type != "event" {
				return
			}
			app.goTracked(func() { app.callEventListeners(eventType, msg) })
		})
	}
	return nil
}

func (app *App) runStartupCallbacks(ctx context.Context) {
	completed := make(map[*EntityListener]bool)

	// entity listeners runOnStartup
	for eid, etls := range app.entityListeners {
		for _, etl := range etls {
			// ensure each ETL only runs once, even if
			// it listens to multiple entities
			if etl.runOnStartup && !completed[etl] {
				// v1 requires automation_triggered before the read. Until that read
				// succeeds, only the attempted ID is known, so the trigger carries
				// stable zero-valued callback fields (including null attributes).
				trigger := startupEntityTrigger(eid)
				evaluation := app.newEvaluation(etl.automationKey, trigger)
				entityState, err := evaluation.getWithContext(ctx, app.state, eid)
				if err != nil {
					slog.Warn("Failed to get entity state \"", eid, "\" during startup, skipping RunOnStartup")
					evaluation.skip("startup_state_query_error", nil, err)
					continue
				}

				completed[etl] = true
				data := EntityData{
					TriggerEntityID: eid,
					FromState:       entityState.State,
					FromAttributes:  entityState.Attributes,
					ToState:         entityState.State,
					ToAttributes:    entityState.Attributes,
					LastChanged:     entityState.LastChanged,
				}
				if !evaluation.runEntityCallback(app, etl.callback, data) {
					evaluation.skip("session_stopping", nil, nil)
				}
			}
		}
	}
}

func (app *App) goTracked(fn func()) bool {
	app.workerAdmissionMu.Lock()
	if app.workerAdmissionClosed || app.sessionStopping() {
		app.workerAdmissionMu.Unlock()
		return false
	}
	app.workers.Add(1)
	app.workerAdmissionMu.Unlock()
	go func() {
		defer app.workers.Done()
		fn()
	}()
	return true
}

// runScheduledActions starts a goroutine to run each `DailySchedule`
// and each `Interval` that has been configured. The `run()` method of
// each of those instances takes care of deciding when to run and
// invoking its callback.
func (app *App) runScheduledActions(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()

	for _, action := range app.scheduledActions {
		wg.Add(1)
		go func(action scheduledAction) {
			defer wg.Done()
			action.run(ctx, app)
		}(action)
	}
}

func (app *App) GetService() *Service {
	return app.service
}

func (app *App) GetState() State {
	return app.state
}
