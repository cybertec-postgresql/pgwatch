package webserver

import "time"

const (
	WebDisableAll string = "all"
	WebDisableUI  string = "ui"
)

// CmdOpts specifies the internal web UI server command-line options
type CmdOpts struct {
	WebDisable               string        `long:"web-disable" mapstructure:"web-disable" description:"Disable REST API and/or web UI" env:"PW_WEBDISABLE" optional:"true" optional-value:"all" choice:"all" choice:"ui"`
	WebAddr                  string        `long:"web-addr" mapstructure:"web-addr" description:"TCP address in the form 'host:port' to listen on" default:":8080" env:"PW_WEBADDR"`
	WebBasePath              string        `long:"web-base-path" mapstructure:"web-base-path" description:"Base path for web UI and API endpoints (e.g., 'pgwatch' for reverse proxy setups)" env:"PW_WEBBASEPATH"`
	WebUser                  string        `long:"web-user" mapstructure:"web-user" description:"Admin username" env:"PW_WEBUSER"`
	WebPassword              string        `long:"web-password" mapstructure:"web-password" description:"Admin password" env:"PW_WEBPASSWORD"`
	WebReadinessMaxGatherAge time.Duration `long:"web-readiness-max-gather-age" mapstructure:"web-readiness-max-gather-age" description:"When greater than 0, /readiness returns 503 if no measurement has been stored within this duration (e.g. '15m'). 0 disables the staleness check (default)" env:"PW_WEBREADINESSMAXGATHERAGE"`
}
