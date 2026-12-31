package render_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/render"
)

// jobFiles are testFiles with the kind Job of the Package jobs, whose steps run an action
// of the Service that they name and of the one in its field service.
func jobFiles(steps string) map[string]string {
	files := stackFiles()
	files["up1x.yaml"] = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/web, ./pkgs/jobs]\n"
	files["pkgs/jobs/up1x-package.yaml"] = "package: { name: jobs, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n"
	files["pkgs/jobs/defs/job.yaml"] = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: jobs.jobs.example.com }
spec:
  group: jobs.example.com
  names: { kind: Job, plural: jobs, singular: job }
  owner: { compose: true }
  versions:
    - name: v1
      schema: { spec: { type: object, properties: { service: { type: string, x-up1x-ref: { kind: web.example.com/Service } } } } }
  actions:
    - name: go
      steps: ` + steps + "\n"
	return files
}

func TestTheTraitsOfAStepAreThoseOfItsTargetOnceThatIsRendered(t *testing.T) {
	t.Parallel()
	light := map[string]render.Action{"deploy": {Traits: kinds.Traits{
		Effect: kinds.EffectRead, Reversibility: kinds.Reversible, Idempotent: new(true), DryRun: new(true), Privilege: kinds.PrivilegeUser, RunsPrograms: new(false),
	}}}
	for name, tt := range map[string]struct {
		target, spec string
		rendered     bool
		effect       kinds.Effect
		privilege    kinds.Privilege
	}{
		"named, and there":    {"service/api", "", true, kinds.EffectRead, kinds.PrivilegeUser},
		"named, and missing":  {"service/api", "", false, kinds.EffectWrite, kinds.PrivilegeRoot},
		"in a field":          {"${self.spec.service}", `{"service": "service/api"}`, true, kinds.EffectRead, kinds.PrivilegeUser},
		"in a field, missing": {"${self.spec.service}", `{"service": "service/api"}`, false, kinds.EffectWrite, kinds.PrivilegeRoot},
		"in an empty field":   {"${self.spec.service}", "", true, kinds.EffectWrite, kinds.PrivilegeRoot},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cat := newCatalog(t, jobFiles(`[{ target: "`+tt.target+`", action: deploy }]`))
			objs := newMemory(cat)
			if tt.rendered {
				objs.putRendered(t, "web.example.com/Service", "api", light)
			}
			res := mustRender(t, &render.Renderer{Catalog: cat, Objects: objs}, newObject(t, cat, "jobs.example.com/Job", "main", tt.spec))
			if got := res.Actions["go"].Traits; got.Effect != tt.effect || got.Privilege != tt.privilege {
				t.Errorf("traits = %+v, want %s as %s", got, tt.effect, tt.privilege)
			}
		})
	}
}

func TestAnObjectDependsOnWhatItsStepsName(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, jobFiles(`[{ target: service/api, action: deploy }, { target: service/api, action: restart }, { target: service/db, action: deploy }, { target: "${self.spec.service}", action: deploy }]`))
	r := &render.Renderer{Catalog: cat, Objects: newMemory(cat)}
	obj := newObject(t, cat, "jobs.example.com/Job", "main", `{"service": "service/db"}`)
	p, err := r.Prepare(t.Context(), render.Input{Object: obj, Owners: rootOwned(obj)})
	if err != nil {
		t.Fatal(err)
	}
	service := func(name string) render.ObjectRef {
		return render.ObjectRef{APIVersion: "web.example.com/v1", Kind: "Service", Name: name}
	}
	if diff := cmp.Diff([]render.ObjectRef{service("api"), service("db")}, p.DependsOn()); diff != "" {
		t.Errorf("DependsOn of the prepared object (-want +got):\n%s", diff)
	}
	res, err := p.Render(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Its converge waits for db, which its spec refers to, and not for api.
	if diff := cmp.Diff([][]render.ObjectRef{{service("db")}, {service("api")}}, [][]render.ObjectRef{res.DependsOn, res.Called}); diff != "" {
		t.Errorf("DependsOn and Called of the rendered object (-want +got):\n%s", diff)
	}
}
