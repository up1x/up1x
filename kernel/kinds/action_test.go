package kinds_test

import (
	"testing"

	"github.com/up1x/up1x/kernel/kinds"
)

func TestTheTargetOfAStepHasThreeForms(t *testing.T) {
	t.Parallel()
	for target, want := range map[string]kinds.StepTarget{
		"host/local":                     {Kind: "host", Name: "local"},
		"host.exec.up1x.dev/local":       {Kind: "host.exec.up1x.dev", Name: "local"},
		"compose/web":                    {Child: "web"},
		"compose.kit.example.com/web":    {Kind: "compose.kit.example.com", Name: "web"},
		"${self.spec.host}":              {Field: "host"},
		"${ self.spec.host }":            {Field: "host"},
		"":                               {},
		"host":                           {},
		"/local":                         {},
		"host/":                          {},
		"host/a/b":                       {},
		"host/Local":                     {},
		"compose/${self.spec.id}":        {},
		"${self.spec.kind}/local":        {},
		"${self.spec.ssh.host}":          {},
		"${self.spec.hosts[0]}":          {},
		"${self.spec.}":                  {},
		"${self.metadata.name}":          {},
		"${inputs.host}":                 {},
		"${self.spec.a}${self.spec.b}":   {},
		"${self.spec.a + self.spec.b}":   {},
		"x${self.spec.host}":             {},
		"${self.spec.host}/${inputs.id}": {},
	} {
		got, err := (&kinds.Step{Target: target}).ParseTarget()
		if got != want || (err != nil) != (want == kinds.StepTarget{}) {
			t.Errorf("target %q = %+v, %v; want %+v", target, got, err, want)
		}
	}
}
