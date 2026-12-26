package core

// KindModel3D is the paid service that turns pictures into 3D models. Like a
// cluster it is owned and shared by nobody: only administrators and
// maintainers may spend its credits.
const KindModel3D = "model3d"

// Models3DStatus is what the console shows of that service. What models cost
// is in credits of the service.
type Models3DStatus struct {
	Service  string `json:"service"`
	LoggedIn bool   `json:"logged_in"`
	// Ended: there was a login, and the service does not accept it any more.
	Ended bool `json:"ended"`
	// Partial: the login is good for making models and lacks a permission
	// Galactus asks for by now. Logging in again gives it.
	Partial bool `json:"partial"`
	// Limit is what sessions may spend in a calendar month (UTC), Spent what
	// they have.
	Limit int `json:"limit"`
	Spent int `json:"spent"`
	// Price is what a model costs at the usual quality.
	Price int `json:"price"`
	// Error says why the service cannot be used although somebody is logged
	// in, or why the last order was refused.
	Error *string `json:"error"`
}
