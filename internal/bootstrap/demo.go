package bootstrap

import "os"

// DemoSMTP is hosting configuration, used only by compiled public-demo code.
func DemoSMTP() string { return os.Getenv("TOGAVSU_DEMO_SMTP") }

// DemoCatalog is the folder of signed package files a demo build's marketplace lists.
// Like DemoSMTP it is hosting configuration, read only by compiled public-demo code.
func DemoCatalog() string { return os.Getenv("TOGAVSU_DEMO_CATALOG") }
