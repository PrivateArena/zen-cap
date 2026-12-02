package display

type Geometry struct {
	X      int
	Y      int
	Width  int
	Height int
}

type Screen struct {
	Index    int
	Name     string
	Geometry Geometry
}

type Window struct {
	ID       uint32
	Title    string
	Class    string
	Geometry Geometry
}

// WindowDetail is everything this package can learn about one client window.
// It exists so callers that need more than a picker label (the /automation HTTP
// API, anything verifying what a window manager actually did) can get it without
// re-implementing the ClientList walk — see X11DisplayManager.GetWindowsDetailed.
type WindowDetail struct {
	Window
	PID      int      // _NET_WM_PID, 0 when the client does not set it
	Instance string   // WM_CLASS instance (the "firefox" next to the "Firefox" class)
	MapState string   // viewable | unviewable | unmapped
	Active   bool     // the window named by _NET_ACTIVE_WINDOW
	States   []string // raw _NET_WM_STATE atom names

	// Grabbability, reported rather than silently used to filter the listing.
	// Without these a caller cannot tell "this window is not in the list" from
	// "this window cannot be read", and a 1x1 InputOnly helper window (SDL2, GTK
	// and friends map one per app, carrying the app's own WM_CLASS) is exactly the
	// case that looks like a bug in the matcher instead of a bug in the selector.
	Depth            int  // colour depth in bits; 0 for an InputOnly window
	HasPixels        bool // InputOutput: it has a drawable that can be captured
	OverrideRedirect bool // popups, menus, tooltips: unmanaged by the window manager
}

type DisplayManager interface {
	GetScreens() ([]Screen, error)
	GetWindows() ([]Window, error)
	GetActiveWindow() (*Window, error)
	Close()
}
