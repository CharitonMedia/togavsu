package modules

import "testing"

func TestIgnoreModuleContextIsTheSecretsRoute(t *testing.T) {
	for _, path := range []string{
		"/api/v1/modules/clock/secrets/api-key",
		"/api/v1/modules/clock/secrets/nested/name",
		"/api/v1/modules/clock/device-context-tokens",
		"/api/v1/modules/clock/device-context-tokens/",
	} {
		if !ignoreModuleContext(path) {
			t.Errorf("%s should ignore a context token", path)
		}
	}
	for _, path := range []string{
		"/api/v1/modules/clock/layout-pages/secrets",
		"/api/v1/modules/clock/layout-pages/secrets/panels/queue/hide",
		"/api/v1/modules/clock/layout-pages/device-context-tokens",
		"/api/v1/modules/clock/layout-pages/device-context-tokens/setups",
		"/api/v1/modules/secrets/layout-pages/review",
		"/api/v1/matters/secrets/close",
	} {
		if ignoreModuleContext(path) {
			t.Errorf("%s lost the viewer's context", path)
		}
	}
}
