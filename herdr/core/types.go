package core

// Info identifies a core: its permanent id and its display name.
type Info struct {
	// ID is the core's permanent random id, reset only when its state is
	// wiped.
	ID string `json:"id"`
	// Name is its display name, the hostname by default.
	Name string `json:"name"`
}

// HelloResult is the core's answer to hello.
type HelloResult struct {
	// Generation is the protocol generation the core speaks.
	Generation int `json:"generation"`
	// Version is the core's release, such as "0.1.23".
	Version string `json:"version"`
	// Core identifies the core.
	Core Info `json:"core"`
	// Framed reports that the connection switched to framed mode.
	Framed bool `json:"framed"`
	// Methods lists every method the core offers.
	Methods []string `json:"methods"`
	// Features lists the protocol features the core offers, such as
	// "attach", "size_control" and "put_chunks".
	Features []string `json:"features"`
	// LoginSession is the OS login the core inherited; nil when unknown.
	LoginSession *LoginSession `json:"login_session,omitempty"`
	// KeepsRunningAfterLogout is true when systemd lingering is enabled,
	// false when programs stop at the last logout, and nil when not
	// applicable or unknown.
	KeepsRunningAfterLogout *bool `json:"keeps_running_after_logout"`
	// LogoutLingerUser is the account for an administrator's
	// "loginctl enable-linger"; empty when not applicable.
	LogoutLingerUser string `json:"logout_linger_user,omitempty"`
}

// LoginSession is the OS login session a core runs in.
type LoginSession struct {
	// ID is the session id.
	ID int `json:"id"`
	// User is the session's user id.
	User int `json:"user"`
	// GUI reports a graphical session; nil when unknown.
	GUI *bool `json:"gui,omitempty"`
}
