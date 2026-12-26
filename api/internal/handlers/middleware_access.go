package handlers

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
)

// Who may do what with a middleware.
//
// A middleware is shared: the routes name it and not the apps it is in front of. Changing
// one changes all of those at once, and can take away their password or send their visitors
// elsewhere, so it takes write access everywhere it is attached.

// middlewareUse is one app with a middleware attached. No environment means every one the
// project has.
type middlewareUse struct {
	app, project, environment string
}

// middlewaresOf lists what a spec attaches, as the operator will see it.
func middlewaresOf(app string, spec map[string]interface{}) map[string][]middlewareUse {
	environments := specEnvironmentNames(spec)
	if len(environments) == 0 {
		environments = []string{""}
	}
	out := map[string][]middlewareUse{}
	for _, environment := range environments {
		names, _ := resolveMiddlewaresForEnv(map[string]interface{}{"spec": spec}, environment)
		for _, name := range names {
			out[name] = append(out[name], middlewareUse{app, getNestedString(spec, "project"), environment})
		}
	}
	return out
}

// middlewareUses finds everywhere each middleware is attached, by its name.
func (h *Handler) middlewareUses(ctx context.Context) (map[string][]middlewareUse, error) {
	apps, err := h.K8s.ListResources(ctx, k8s.VestaAppGVR, vestaSystemNS, "")
	if err != nil {
		return nil, fmt.Errorf("failed to list apps: %w", err)
	}
	out := map[string][]middlewareUse{}
	for i := range apps.Items {
		spec, _, _ := unstructuredNestedMap(apps.Items[i].Object, "spec")
		for name, uses := range middlewaresOf(apps.Items[i].GetName(), spec) {
			out[name] = append(out[name], uses...)
		}
	}
	return out, nil
}

// checkMiddleware refuses to change a middleware for somebody who may not change every app
// it is attached to, or the project it belongs to if it names one.
func (h *Handler) checkMiddleware(c *gin.Context, spec map[string]interface{}, uses []middlewareUse) error {
	if c.GetString("role") == rbac.RoleViewer {
		return errRefused{http.StatusForbidden, "viewers cannot change middlewares"}
	}
	if project, environment := getNestedString(spec, "project"), getNestedString(spec, "environment"); project != "" &&
		!h.roleAllowsIn(c, project, environment, rbac.ActionWrite) {
		return errRefused{http.StatusForbidden, "insufficient permissions: this needs " + rbac.RequiredRole(rbac.ActionWrite) + " on " + project}
	}
	for _, use := range uses {
		var environments []string
		if use.environment != "" {
			environments = []string{use.environment}
		}
		err := h.checkEnvironments(c, use.project, environments, rbac.ActionWrite)
		if err == nil && use.environment == "" && !h.roleAllowsIn(c, use.project, "", rbac.ActionWrite) {
			err = errRefused{http.StatusForbidden, "insufficient permissions on " + use.project}
		}
		var refused errRefused
		if err != nil && !stderrors.As(err, &refused) {
			return err
		}
		if err != nil {
			where := "an app you do not have access to"
			if h.roleAllowsIn(c, use.project, use.environment, rbac.ActionRead) {
				where = use.app + ". " + refused.message
			}
			return errRefused{http.StatusForbidden, "this middleware is also in front of " + where}
		}
	}
	return nil
}

// middlewareFor is a middleware as the caller may see it, and whether they may at all. One
// that names no project is there for everybody to attach. Its settings are only for those
// who may change them: a header can hold a token.
func (h *Handler) middlewareFor(c *gin.Context, obj *unstructured.Unstructured, uses map[string][]middlewareUse, dashboard []string) (map[string]interface{}, bool) {
	item := middlewareToResponse(obj)
	spec, _, _ := unstructuredNestedMap(obj.Object, "spec")
	guardsVesta := c.GetString("role") != rbac.RoleAdmin && slices.Contains(dashboard, obj.GetName())
	if !guardsVesta && h.checkMiddleware(c, spec, uses[obj.GetName()]) == nil {
		return item, true
	}
	item["canEdit"] = false
	item["config"] = map[string]interface{}{}
	delete(item, "appliedNamespaces")
	project := getNestedString(spec, "project")
	return item, project == "" || h.roleAllowsIn(c, project, getNestedString(spec, "environment"), rbac.ActionRead)
}

// dashboardGuards names what is in front of the dashboard, for showing. Changes are refused
// by guardsDashboard, which does not go ahead when it cannot tell.
func (h *Handler) dashboardGuards(ctx context.Context) []string {
	ing, err := h.findUIIngress(ctx)
	if err != nil {
		return nil
	}
	return dashboardMiddlewareNames(ing)
}

// existingMiddleware finds the middleware a change is for, and where it is attached. It
// answers the request itself when there is none or the caller may not change it.
func (h *Handler) existingMiddleware(c *gin.Context) (*unstructured.Unstructured, []middlewareUse, bool) {
	name := c.Param("name")
	obj, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaMiddlewareGVR, vestaSystemNS, name)
	if err != nil && !errors.IsNotFound(err) {
		refusedWith(c, err)
		return nil, nil, false
	}
	uses, usesErr := h.middlewareUses(c.Request.Context())
	if refusedWith(c, usesErr) {
		return nil, nil, false
	}
	if err == nil {
		if _, visible := h.middlewareFor(c, obj, uses, nil); visible {
			spec, _, _ := unstructuredNestedMap(obj.Object, "spec")
			return obj, uses[name], !refusedWith(c, h.checkMiddleware(c, spec, uses[name]))
		}
	}
	c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "middleware not found"})
	return nil, nil, false
}

// limitedAway says which limit of a middleware keeps it from an app: its project, app or
// environment. Empty means none does.
func limitedAway(limits map[string]interface{}, use middlewareUse) string {
	for _, l := range []struct{ field, value string }{
		{"project", use.project}, {"app", use.app}, {"environment", use.environment},
	} {
		if limit := getNestedString(limits, l.field); limit != "" && limit != l.value {
			return l.field
		}
	}
	return ""
}

// checkNewLimits refuses to limit a middleware to somewhere that leaves out an app it is
// already in front of. The app would keep it, and look as if it could not have it.
func checkNewLimits(before, after map[string]interface{}, uses []middlewareUse) error {
	for _, use := range uses {
		if field := limitedAway(after, use); field != "" && limitedAway(before, use) == "" {
			return errRefused{http.StatusConflict, fmt.Sprintf("this middleware is attached to %s in %s, which is outside that %s: detach it there first", use.app, use.project, field)}
		}
	}
	return nil
}

// checkAttached refuses to attach a middleware to an app outside the project, app or
// environment it is limited to. before is what the app had: keeping that is not attaching.
func (h *Handler) checkAttached(ctx context.Context, before map[string][]middlewareUse, app string, spec map[string]interface{}) error {
	for name, uses := range middlewaresOf(app, spec) {
		uses = slices.DeleteFunc(uses, func(use middlewareUse) bool { return slices.Contains(before[name], use) })
		if len(uses) == 0 {
			continue
		}
		obj, err := h.K8s.GetResource(ctx, k8s.VestaMiddlewareGVR, vestaSystemNS, name)
		if errors.IsNotFound(err) {
			continue // the operator reports it on the app
		}
		if err != nil {
			return err
		}
		limits, _, _ := unstructuredNestedMap(obj.Object, "spec")
		for _, use := range uses {
			if field := limitedAway(limits, use); field != "" {
				return errRefused{http.StatusBadRequest, fmt.Sprintf("the middleware %q cannot be used here: it is limited to another %s", name, field)}
			}
		}
	}
	return nil
}
