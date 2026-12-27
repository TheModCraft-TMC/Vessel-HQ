// Package runs is the HTTP API of GitOps runs, the jobs of the Workflows > Jobs tab.
package runs

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strconv"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	gitopsruns "github.com/portainer/portainer/api/gitops/runs"
	"github.com/portainer/portainer/api/http/security"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"

	"github.com/gorilla/mux"
)

const (
	defaultLimit = 50
	maxLimit     = 200
)

// Handler serves the GitOps runs API
type Handler struct {
	*mux.Router
	dataStore dataservices.DataStore
}

// Run is a GitOps run as the API returns it
type Run struct {
	portainer.GitOpsRun
	// Status is the overall state of the run
	Status gitopsruns.Status `json:"status" example:"success" enums:"running,success,partial,failed"`
	// SourceName is the name of the GitOps source
	SourceName string `json:"sourceName" example:"infra"`
}

// NewHandler returns the handler; it expects authenticated requests
func NewHandler(dataStore dataservices.DataStore) *Handler {
	h := &Handler{Router: mux.NewRouter(), dataStore: dataStore}

	h.Handle("/gitops/runs", httperror.LoggerHandler(h.list)).Methods(http.MethodGet)
	h.Handle("/gitops/runs/{id}", httperror.LoggerHandler(h.get)).Methods(http.MethodGet)

	return h
}

// @id GitOpsRunsList
// @summary List GitOps runs
// @description Lists the GitOps jobs, newest first: polls of a source that redeployed stacks and repository
// @description discovery checks. Non-administrators only see runs of sources they can read, with the workloads
// @description of environments they can access.
// @description **Access policy**: authenticated
// @tags gitops
// @security ApiKeyAuth
// @security jwt
// @produce json
// @param sourceId query int false "Only runs of this source"
// @param status query string false "Only runs with this status" Enums(running,success,partial,failed)
// @param start query int false "Pagination start index"
// @param limit query int false "Pagination limit, at most 200"
// @success 200 {array} Run
// @failure 400 "Invalid request"
// @failure 500 "Server error"
// @router /gitops/runs [get]
func (h *Handler) list(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	sourceID, _ := request.RetrieveNumericQueryParameter(r, "sourceId", true)
	status, _ := request.RetrieveQueryParameter(r, "status", true)
	start, _ := request.RetrieveNumericQueryParameter(r, "start", true)
	limit, _ := request.RetrieveNumericQueryParameter(r, "limit", true)
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	start = max(start, 0)

	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve info from request context", err)
	}

	var result []Run
	if err := h.dataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		stored, err := tx.GitOpsRun().ReadAll()
		if err != nil {
			return err
		}

		slices.SortFunc(stored, func(a, b portainer.GitOpsRun) int { return cmp.Compare(b.ID, a.ID) })

		visible, err := newVisibility(tx, securityContext)
		if err != nil {
			return err
		}

		for _, run := range stored {
			if sourceID != 0 && run.SourceID != portainer.SourceID(sourceID) {
				continue
			}

			view, ok, err := visible.run(tx, run)
			if err != nil {
				return err
			} else if !ok || (status != "" && string(view.Status) != status) {
				continue
			}

			result = append(result, view)
		}

		return nil
	}); err != nil {
		return httperror.InternalServerError("Unable to read GitOps runs", err)
	}

	w.Header().Set("X-Total-Count", strconv.Itoa(len(result)))

	page := []Run{}
	if start < len(result) {
		page = result[start:min(start+limit, len(result))]
	}

	return response.JSON(w, page)
}

// @id GitOpsRunGet
// @summary Get a GitOps run
// @description **Access policy**: authenticated
// @tags gitops
// @security ApiKeyAuth
// @security jwt
// @produce json
// @param id path int true "Run identifier"
// @success 200 {object} Run
// @failure 404 "Run not found"
// @failure 500 "Server error"
// @router /gitops/runs/{id} [get]
func (h *Handler) get(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	id, err := request.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid run identifier route variable", err)
	}

	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve info from request context", err)
	}

	var (
		view Run
		ok   bool
	)
	if err := h.dataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		run, err := tx.GitOpsRun().Read(portainer.GitOpsRunID(id))
		if err != nil {
			return err
		}

		visible, err := newVisibility(tx, securityContext)
		if err != nil {
			return err
		}

		view, ok, err = visible.run(tx, *run)

		return err
	}); h.dataStore.IsErrObjectNotFound(err) {
		return httperror.NotFound("Unable to find a GitOps run with the specified identifier", err)
	} else if err != nil {
		return httperror.InternalServerError("Unable to read the GitOps run", err)
	}

	if !ok {
		// The same answer as a run that does not exist
		return httperror.NotFound("Unable to find a GitOps run with the specified identifier", errors.New("run not visible"))
	}

	return response.JSON(w, view)
}

// visibility decides what a user may see of runs
type visibility struct {
	admin        bool
	userContext  source.UserContext
	environments map[portainer.EndpointID]bool
	sources      map[portainer.SourceID]*portainer.Source
}

func newVisibility(tx dataservices.DataStoreTx, securityContext *security.RestrictedRequestContext) (*visibility, error) {
	v := &visibility{
		admin:       securityContext.IsAdmin,
		userContext: source.NewUserContext(securityContext.User, securityContext.UserMemberships),
		sources:     map[portainer.SourceID]*portainer.Source{},
	}

	if v.admin {
		return v, nil
	}

	endpoints, err := tx.Endpoint().Endpoints()
	if err != nil {
		return nil, err
	}

	groups, err := tx.EndpointGroup().ReadAll()
	if err != nil {
		return nil, err
	}

	v.environments = map[portainer.EndpointID]bool{}
	for _, endpoint := range security.FilterEndpoints(endpoints, groups, securityContext) {
		v.environments[endpoint.ID] = true
	}

	return v, nil
}

// run returns the view of run that the user may see, or false when the user may see none of
// it: a non-administrator sees runs of sources they can read, with only the workloads of
// environments they can access, and no run without such a workload
func (v *visibility) run(tx dataservices.DataStoreTx, run portainer.GitOpsRun) (Run, bool, error) {
	src, ok := v.sources[run.SourceID]
	if !ok {
		stored, err := tx.Source().Read(v.userContext, run.SourceID)
		switch {
		case err == nil:
			src = stored
		case tx.IsErrObjectNotFound(err), errors.Is(err, source.ErrNotEnoughPermission):
			src = nil
		default:
			return Run{}, false, err
		}

		v.sources[run.SourceID] = src
	}

	if src == nil && !v.admin {
		return Run{}, false, nil
	}

	if !v.admin {
		run.Items = slices.DeleteFunc(slices.Clone(run.Items), func(item portainer.GitOpsRunItem) bool {
			return !v.environments[item.EnvironmentID]
		})

		if len(run.Items) == 0 {
			return Run{}, false, nil
		}
	}

	if err := gitopsruns.Resolve(tx, &run); err != nil {
		return Run{}, false, err
	}

	view := Run{GitOpsRun: run, Status: gitopsruns.RunStatus(run)}
	if src != nil {
		view.SourceName = src.Name
	}

	return view, true, nil
}
