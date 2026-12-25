// Package brand holds the few strings that name the software itself. What
// people see is the instance name from the configuration.
package brand

// Software is the name of the program, for version output and user agents.
const Software = "Merganser"

// Version is set at build time.
var Version = "0.1.0"

// UserAgent identifies outgoing requests.
func UserAgent() string { return Software + "/" + Version }
