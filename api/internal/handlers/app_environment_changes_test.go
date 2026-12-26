package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

func TestWhichEnvironmentsAnUpdateReaches(t *testing.T) {
	const before = `{"project":"shop","image":{"repository":"r/web","pullPolicy":"IfNotPresent"},"service":{"type":"ClusterIP","ports":[{"port":80,"protocol":"TCP"}]},
		"environments":[{"name":"dev"},{"name":"prod","replicas":3,"image":{"tag":"p"},"ingress":{"middlewares":["gate"]}}]}`
	for name, tc := range map[string]struct {
		old, new, want string
	}{
		"nothing":               {`"port":80`, `"port":80`, ""},
		"written differently":   {`{"name":"dev"}`, `{"replicas":1,"ingress":null,"name":"dev","image":null}`, ""},
		"defaults left out":     {`"type":"ClusterIP","ports":[{"port":80,"protocol":"TCP"}]`, `"ports":[{"port":80}]`, ""},
		"sleep never turned on": {`"project":"shop"`, `"project":"shop","sleep":{"enabled":false}`, ""},
		"reordered":             {`[{"name":"dev"},{"name":"prod",`, `[{"name":"prod",`, "dev"}, // dev is gone as well
		"dev":                   {`{"name":"dev"}`, `{"name":"dev","replicas":2}`, "dev"},
		"prod's image":          {`"tag":"p"`, `"tag":"evil"`, "prod"},
		"prod's protection":     {`["gate"]`, `[]`, "prod"},
		"prod's replicas":       {`"replicas":3,`, ``, "prod"},
		"prod named twice":      {`{"name":"dev"}`, `{"name":"dev"},{"name":"prod","image":{"tag":"evil"}}`, "prod"},
		"a new one":             {`{"name":"dev"}`, `{"name":"dev"},{"name":"qa"}`, "qa"},
		"shared image":          {`"repository":"r/web"`, `"repository":"evil"`, "all"},
		"shared port":           {`"port":80`, `"port":81`, "all"},
		"shared sleep":          {`"project":"shop"`, `"project":"shop","sleep":{"enabled":true}`, "all"},
		"one without a name":    {`{"name":"dev"}`, `{"name":"dev"},{"replicas":2}`, "all"},
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(before, tc.old) {
				t.Fatalf("%s is not in the app", tc.old)
			}
			split := func(text string) appSpecParts {
				var spec map[string]interface{}
				if err := json.Unmarshal([]byte(text), &spec); err != nil {
					t.Fatal(err)
				}
				parts, err := splitAppSpec(spec)
				if err != nil {
					t.Fatal(err)
				}
				return parts
			}
			names, all := changedEnvironments(split(before), split(strings.Replace(before, tc.old, tc.new, 1)))
			sort.Strings(names)
			got := strings.Join(names, " ")
			if all {
				got = "all"
			}
			if got != tc.want {
				t.Errorf("reaches %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAnUpdateNeedsTheRoleWhereItReaches(t *testing.T) {
	dsn := os.Getenv("VESTA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VESTA_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	database, err := db.New(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.SetSetting(ctx, db.SettingRBACEnforcement, "true", ""); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.DeleteSetting(ctx, db.SettingRBACEnforcement) }()

	stamp := time.Now().UnixNano()
	shop, bank := fmt.Sprintf("shop-%d", stamp), fmt.Sprintf("bank-%d", stamp)
	user := func(name, project, prodRole string) string {
		id := fmt.Sprintf("%s-%d", name, stamp)
		u, err := database.CreateUser(ctx, id+"@example.com", id, "Passw0rd-test", name, "developer")
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{shop, bank} {
			if err := database.AddProjectMember(ctx, p, u.ID, "maintainer"); err != nil {
				t.Fatal(err)
			}
		}
		if project != "" {
			if err := database.SetProjectEnvRole(ctx, project, "prod", u.ID, prodRole); err != nil {
				t.Fatal(err)
			}
		}
		return u.ID
	}
	full, viewsProd, deploysProd := user("full", "", ""), user("viewsprod", shop, "viewer"), user("deploysprod", shop, "deployer")
	viewsBankProd := user("viewsbankprod", bank, "viewer")

	const dev, prod = `{"name":"dev","replicas":2,"image":{"tag":"d"}}`, `{"name":"prod","replicas":3,"image":{"tag":"p"},"ingress":{"domains":["a.test"],"tls":true,"clusterIssuer":"le","middlewares":["gate"]}}`
	const listed = `,"environments":[` + dev + `,` + prod + `]`
	envs := func(items ...string) string { return `{"environments":[` + strings.Join(items, ",") + `]}` }
	// What the edit form sends for prod when nobody touched it: no middlewares, no tag.
	const untouched = `{"name":"prod","replicas":3,"image":{"tag":"p"},"ingress":{"domains":["a.test"],"tls":true,"clusterIssuer":"le"}}`
	form := func(env, port string) string {
		return `{"image":{"repository":"r/web","pullPolicy":"IfNotPresent"},"runtime":{"command":null,"args":null,"volumes":null,"port":` + port + `},
			"healthCheck":null,"git":null,"build":null,"sleep":{"enabled":false},"environments":[` + env + `,` + untouched + `]}`
	}

	for _, tc := range []struct {
		name, user, role, environments, body string
		code                                 int
	}{
		{"dev only", viewsProd, "developer", listed, envs(`{"name":"dev","replicas":5}`, prod), 200},
		{"the form, dev changed", viewsProd, "developer", listed, form(`{"name":"dev","replicas":5,"image":null,"ingress":null}`, "80"), 200},
		{"the form, port changed", viewsProd, "developer", listed, form(dev, "81"), 403},
		{"prod's image", viewsProd, "developer", listed, envs(dev, strings.Replace(prod, `"p"`, `"evil"`, 1)), 403},
		{"prod's image, as deployer", deploysProd, "developer", listed, envs(dev, strings.Replace(prod, `"p"`, `"evil"`, 1)), 403},
		{"prod's protection", viewsProd, "developer", listed, envs(dev, strings.Replace(prod, `["gate"]`, `[]`, 1)), 403},
		{"prod removed", viewsProd, "developer", listed, envs(dev), 403},
		{"the list removed", viewsProd, "developer", listed, `{"environments":null}`, 403},
		{"shared setting", viewsProd, "developer", listed, `{"securityProfile":"none"}`, 403},
		{"stopping it", viewsProd, "developer", listed, `{"desiredState":"stopped"}`, 403},
		{"moved away", viewsProd, "developer", listed, `{"project":"` + bank + `"}`, 403},
		{"moved into a prod they only view", viewsBankProd, "developer", listed, `{"project":"` + bank + `"}`, 403},
		{"moved, dev only", viewsBankProd, "developer", `,"environments":[` + dev + `]`, `{"project":"` + bank + `"}`, 200},
		{"not deployed to prod", viewsProd, "developer", `,"environments":[` + dev + `]`, `{"securityProfile":"none"}`, 200},
		{"prod added", viewsProd, "developer", `,"environments":[` + dev + `]`, envs(dev, prod), 403},
		{"runs everywhere", viewsProd, "developer", ``, `{"securityProfile":"none"}`, 403},
		{"runs everywhere, list started", viewsProd, "developer", ``, envs(dev), 403},
		{"maintainer everywhere", full, "developer", listed, `{"securityProfile":"none","environments":[` + dev + `]}`, 200},
		{"admin", viewsProd, "admin", listed, `{"securityProfile":"none","environments":[` + dev + `]}`, 200},
	} {
		app := scalableApp(t, `{"project":"`+shop+`","image":{"repository":"r/web","tag":"base","pullPolicy":"IfNotPresent"},"runtime":{"port":80}`+tc.environments+`}`)
		inProject := obj{"environments": []interface{}{obj{"name": "dev"}, obj{"name": "prod"}}}
		h := newEnvHandler(t, app, resource("VestaProject", shop, obj{}, inProject), resource("VestaProject", bank, obj{}, inProject))
		h.DB = database
		before, _ := json.Marshal(getObj(t, h, k8s.VestaAppGVR, "web"))
		w := appRequest(h, tc.role, tc.user, "PUT", "/apps/web", tc.body)
		if w.Code != tc.code {
			t.Errorf("%s: %d %s, want %d", tc.name, w.Code, w.Body, tc.code)
		}
		after, _ := json.Marshal(getObj(t, h, k8s.VestaAppGVR, "web"))
		if tc.code == 403 && string(before) != string(after) {
			t.Errorf("%s: refused, and still changed the app", tc.name)
		}
	}
}
