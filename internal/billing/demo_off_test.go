//go:build !demo

package billing

import (
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"testing"
)

func TestNormalBuildRealLawPayGateway(t *testing.T) {
	g := (&Service{}).gateway(lawPaySettings{base: "https://api.8am.com/v1", secret: "synthetic-secret"})
	real, ok := g.(*adapters.LawPayHTTP)
	if !ok || real.Base != "https://api.8am.com/v1" || real.SecretKey != "synthetic-secret" {
		t.Fatalf("real gateway path changed: %#v", g)
	}
}
