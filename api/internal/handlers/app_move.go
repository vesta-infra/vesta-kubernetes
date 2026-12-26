package handlers

import (
	stderrors "errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/api/errors"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/middleware"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
)

// errRefused is why a change to an app was turned down, with the status to answer.
type errRefused struct {
	code    int
	message string
}

func (e errRefused) Error() string { return e.message }

// mayAddApps checks a project named in a request body, which the route's own gate cannot
// see. A project decides where an app runs and which credentials it gets, so naming one
// takes the same access as creating an app there. Nil means go ahead.
func (h *Handler) mayAddApps(c *gin.Context, project string) error {
	// Before looking the project up, so the answer does not say whether it exists.
	if !rbac.Can(middleware.EffectiveRoleFor(c, h.DB, project, ""), rbac.ActionWrite) {
		return errRefused{http.StatusForbidden, "you do not have permission to add apps to that project"}
	}
	if _, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaProjectGVR, vestaSystemNS, project); err != nil {
		if errors.IsNotFound(err) {
			return errRefused{http.StatusNotFound, "project not found"}
		}
		return err
	}
	return nil
}

// refusedWith answers a request that a check turned down or could not decide, and reports
// whether it did. An errRefused brings its own status; anything else is a 500.
func refusedWith(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	code := http.StatusInternalServerError
	var refused errRefused
	if stderrors.As(err, &refused) {
		code = refused.code
	}
	c.JSON(code, models.ErrorResponse{Code: code, Message: err.Error()})
	return true
}

// checkAppMove decides whether an update may put an app in the project it names.
//
// The route checks the project the app is in now; naming another has to be checked here.
func (h *Handler) checkAppMove(c *gin.Context, patch, spec map[string]interface{}) error {
	raw, set := patch["project"]
	if !set {
		return nil
	}
	project, _ := raw.(string)
	if project == "" {
		return errRefused{http.StatusBadRequest, "project must be the name of a project"}
	}
	if project == getNestedString(spec, "project") {
		return nil
	}
	return h.mayAddApps(c, project)
}
