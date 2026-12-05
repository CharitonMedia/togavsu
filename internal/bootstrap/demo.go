package bootstrap

import "os"

// DemoSMTP is hosting configuration, used only by compiled public-demo code.
func DemoSMTP() string { return os.Getenv("TOGAVSU_DEMO_SMTP") }
