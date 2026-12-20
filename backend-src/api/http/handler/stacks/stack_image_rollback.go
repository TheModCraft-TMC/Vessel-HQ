package stacks

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	httperrors "github.com/portainer/portainer/api/http/errors"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/stacks/deployments"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/api/stacks/updatehistory"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"

	"github.com/pkg/errors"
	"github.com/rs/zerolog/log"
	"github.com/segmentio/encoding/json"
)

const maxRollbackServices = 100

type stackImageRollbackPayload struct {
	// Services to roll back, by stack file or Swarm service name. When empty, every
	// service with a recorded previous digest is rolled back.
	Services []string `json:"services" example:"web"`
	// Expected is the rollback the user confirmed. When set, the rollback is refused
	// unless it moves exactly these services between these digests.
	Expected []expectedRollback `json:"expected,omitempty"`
}

type expectedRollback struct {
	// Service is the stack file service name
	Service string `json:"service" example:"web"`
	// FromDigest is the digest the service runs now; not checked when empty
	FromDigest string `json:"fromDigest,omitempty" example:"sha256:9a1b..."`
	// ToDigest is the digest the service returns to
	ToDigest string `json:"toDigest" example:"sha256:4f2c..."`
}

func (payload *stackImageRollbackPayload) Validate(r *http.Request) error {
	if len(payload.Services) > maxRollbackServices || len(payload.Expected) > maxRollbackServices {
		return errors.New("Too many services")
	}

	return nil
}

// rollbackAllowedStatus tells whether a stack in this status can be rolled back:
// it must run and no deployment may be in progress.
func rollbackAllowedStatus(status portainer.StackStatus) bool {
	return status == portainer.StackStatusActive
}

// matchesExpected tells whether the plan is the rollback the user confirmed.
func matchesExpected(targets []updatehistory.RollbackTarget, expected []expectedRollback) bool {
	if len(expected) == 0 {
		return true
	}
	if len(targets) != len(expected) {
		return false
	}

	byService := make(map[string]expectedRollback, len(expected))
	for _, e := range expected {
		byService[e.Service] = e
	}

	for _, target := range targets {
		e, ok := byService[target.Service]
		if !ok || e.ToDigest != target.ToDigest || (e.FromDigest != "" && e.FromDigest != target.FromDigest) {
			return false
		}
	}

	return true
}

type stackImageRollbackResponse struct {
	// Targets are the services being rolled back and the digests they return to
	Targets []updatehistory.RollbackTarget `json:"targets"`
	// ImagePins are the stack's digest pins, by stack file service name
	ImagePins map[string]portainer.StackImagePin `json:"imagePins"`
	// SchedulePaused tells that an automatic extension image schedule of the stack was switched to monitor-only
	SchedulePaused bool `json:"schedulePaused"`
}

type stackImagePinsResponse struct {
	// ImagePins are the stack's remaining digest pins, by stack file service name
	ImagePins map[string]portainer.StackImagePin `json:"imagePins"`
}

// @id StackImageRollback
// @summary Roll services of a stack back to their previous image digest
// @description Roll back Compose or Swarm services to the digest they ran before their last recorded image
// @description update, and pin them to it: every later deployment, Git sync, webhook or image update keeps
// @description them on that digest until the pin is cleared. An automatic extension image schedule of the
// @description stack is switched to monitor-only. The stored stack files are deployed as they are, without a
// @description Git fetch; only the pinned images are pulled. A service is refused when it no longer runs the
// @description digest its last update deployed, or when no previous digest is recorded.
// @description The deployment is asynchronous: its outcome is written to the update history.
// @description **Access policy**: restricted, same as updating the stack
// @tags stacks
// @security ApiKeyAuth
// @security jwt
// @accept json
// @produce json
// @param id path int true "Stack identifier"
// @param body body stackImageRollbackPayload true "Services to roll back"
// @success 200 {object} stackImageRollbackResponse "Rollback accepted"
// @failure 400 "Invalid request"
// @failure 403 "Permission denied"
// @failure 404 "Stack not found"
// @failure 409 "The stack is not running, a deployment is in progress, a service cannot be rolled back, or the confirmed digests changed"
// @failure 500 "Server error"
// @failure 503 "Image update history unavailable"
// @router /stacks/{id}/image_rollback [post]
func (handler *Handler) stackImageRollback(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	stackID, err := request.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid stack identifier route variable", err)
	}

	var payload stackImageRollbackPayload
	if err := request.DecodeAndValidateJSONPayload(r, &payload); err != nil {
		return httperror.BadRequest("Invalid request payload", err)
	}

	if handler.UpdateHistory == nil {
		return httperror.NewError(http.StatusServiceUnavailable, "Image update history is unavailable", nil)
	}

	var stack *portainer.Stack
	var endpoint *portainer.Endpoint
	var entries []portainer.ImageUpdateHistoryEntry
	if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		var httpErr *httperror.HandlerError
		stack, endpoint, httpErr = handler.authorizeImagePinChangeTx(tx, r, portainer.StackID(stackID))
		if httpErr != nil {
			return httpErr
		}

		entries, err = tx.ImageUpdateHistory().ReadByStack(stack.ID)
		if err != nil {
			return httperror.InternalServerError("Unable to read the image update history", err)
		}

		return nil
	}); err != nil {
		return response.TxErrorResponse(err)
	}

	if stackutils.IsRelativePathStack(stack) {
		return httperror.BadRequest("Rollback is not available for stacks deployed from a relative path on the environment", nil)
	}

	if stack.Status == portainer.StackStatusDeploying {
		return httperror.Conflict("Unable to roll back the stack", errors.New("Stack deployment is already in progress"))
	}

	// A rollback deploys only the rolled back services: it would neither start a
	// stopped stack nor recover one in error
	if !rollbackAllowedStatus(stack.Status) {
		msg := "Rollback needs a running stack; start or redeploy the stack first"
		return httperror.Conflict(msg, errors.New(msg))
	}

	current, err := handler.UpdateHistory.Workloads(r.Context(), endpoint, stack)
	if err != nil {
		return httperror.InternalServerError("Unable to read the images the stack's services run", err)
	}

	targets, refusals := updatehistory.PlanRollback(stack, entries, current, payload.Services)
	if len(refusals) > 0 {
		msg := "Unable to roll back: " + updatehistory.RefusedServices(refusals)
		return httperror.Conflict(msg, errors.New(msg))
	}

	if !matchesExpected(targets, payload.Expected) {
		msg := "The digests to roll back changed since the rollback was confirmed; refresh and try again"
		return httperror.Conflict(msg, errors.New(msg))
	}

	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve info from request context", err)
	}

	var (
		live             *portainer.Stack
		previousPins     map[string]portainer.StackImagePin
		deploymentConfig deployments.StackDeploymentConfiger
		pausedSchedules  map[int]int
		actor            updatehistory.Actor
	)
	if err := handler.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		live, err = tx.Stack().Read(stack.ID)
		if err != nil {
			return httperror.InternalServerError("Unable to find a stack with the specified identifier inside the database", err)
		}

		if reviewErr := checkExtensionReview(tx, r, live); reviewErr != nil {
			return reviewErr
		}

		// The stack, its pins and its history must still be the ones the plan was made from
		current, err := tx.ImageUpdateHistory().ReadByStack(stack.ID)
		if err != nil {
			return httperror.InternalServerError("Unable to read the image update history", err)
		}
		if !rollbackAllowedStatus(live.Status) || live.Name != stack.Name || live.EndpointID != stack.EndpointID || live.Type != stack.Type ||
			live.UpdateDate != stack.UpdateDate || !maps.Equal(live.ImagePins, stack.ImagePins) || !slices.Equal(current, entries) {
			return httperror.Conflict("Unable to roll back the stack", errors.New("The stack changed or a deployment started; refresh and try again"))
		}

		user, err := tx.User().Read(securityContext.UserID)
		if err != nil {
			return httperror.InternalServerError("Unable to load user information from the database", err)
		}
		actor = updatehistory.UserActor(user)

		previousPins = maps.Clone(live.ImagePins)
		if live.ImagePins == nil {
			live.ImagePins = map[string]portainer.StackImagePin{}
		}
		now := time.Now().Unix()
		for _, target := range targets {
			live.ImagePins[target.Service] = portainer.StackImagePin{Image: target.PinnedImage, Digest: target.ToDigest, PinnedAt: now, PinnedBy: user.Username}
		}

		live.UpdatedBy = user.Username
		live.UpdateDate = now
		stackutils.PrepareStackStatusForDeployment(live)
		if err := tx.Stack().Update(live.ID, live); err != nil {
			return httperror.InternalServerError("Unable to persist the stack changes inside the database", err)
		}

		if pausedSchedules, err = pauseAutomaticImageSchedulesTx(tx, live); err != nil {
			return httperror.InternalServerError("Unable to switch the stack's image schedule to monitor-only", err)
		}

		// Deploy the stored files as they are: no prune, no pull beyond the pinned images
		switch live.Type {
		case portainer.DockerSwarmStack:
			deploymentConfig, err = deployments.CreateSwarmStackDeploymentConfigTx(tx, securityContext, live, endpoint, handler.FileService, handler.StackDeployer, false, false)
		default:
			deploymentConfig, err = deployments.CreateComposeStackDeploymentConfigTx(tx, securityContext, live, endpoint, handler.FileService, handler.StackDeployer, false, false, false)
		}
		if err != nil {
			return httperror.InternalServerError("Unable to prepare the stack deployment", err)
		}

		writeImagePinActivityTx(tx, actor.Name, "image.rollback.requested", imagePinActivity{Services: targetServices(targets)}, live)

		return nil
	}); err != nil {
		return response.TxErrorResponse(err)
	}

	services := targetServices(targets)
	expected := make(map[string]string, len(targets))
	for _, target := range targets {
		expected[target.WorkloadKey] = target.ToDigest
	}

	// Compose deploys only the rolled back services
	if live.Type == portainer.DockerComposeStack {
		deploymentConfig = selectedServicesDeployment{StackDeploymentConfiger: deploymentConfig, services: services}
	}

	deployment := &rollbackDeployment{targets: targets}
	deployment.StackDeploymentConfiger = handler.UpdateHistory.Deployment(deploymentConfig, endpoint, live, updatehistory.Options{
		Trigger:  portainer.ImageUpdateTriggerRollback,
		Actor:    actor,
		Expected: expected,
		Settled:  deployment.settle,
	})

	postDeploy := func(ctx context.Context, deployErr error) {
		handler.finishRollback(live, actor.Name, deployment.result(), previousPins, pausedSchedules)
	}

	// The history entry ends with the verified result, not only the deployment's
	recorded := handler.historyDeployment(deployment, live, handler.requestAttempt(r, portainer.StackDeploymentActionRollback))

	go stackDeploy(handler.DataStore, live.ID, recorded, postDeploy)

	return response.JSON(w, stackImageRollbackResponse{Targets: targets, ImagePins: pinsOrEmpty(live.ImagePins), SchedulePaused: len(pausedSchedules) > 0})
}

// rollbackDeployment verifies a rollback after its deployment: each service must
// run the digest it returns to. A deployment that succeeded but left a service on
// another digest fails, so the stack shows the error.
type rollbackDeployment struct {
	deployments.StackDeploymentConfiger
	targets []updatehistory.RollbackTarget

	mu      sync.Mutex
	settled bool
	entries map[string]portainer.ImageUpdateHistoryEntry
	reached []string
	failed  []string
}

// settle receives the outcome the update history recorded for each service.
func (d *rollbackDeployment) settle(entries []portainer.ImageUpdateHistoryEntry) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.settled = true
	d.entries = make(map[string]portainer.ImageUpdateHistoryEntry, len(entries))
	for _, entry := range entries {
		d.entries[entry.WorkloadKey] = entry
	}
}

func (d *rollbackDeployment) Deploy(ctx context.Context) error {
	deployErr := d.StackDeploymentConfiger.Deploy(ctx)

	d.mu.Lock()
	defer d.mu.Unlock()

	for _, target := range d.targets {
		entry, recorded := d.entries[target.WorkloadKey]
		switch {
		case recorded && entry.DeployedDigest == target.ToDigest:
			// Reached, even when the deployment failed for another service
			d.reached = append(d.reached, target.Service)
		case deployErr == nil && (!d.settled || (recorded && entry.Outcome == portainer.ImageUpdateOutcomeUnknown)):
			// Swarm still replacing tasks, or nothing could be checked: the
			// pinned image was deployed, keep the pin
			d.reached = append(d.reached, target.Service)
		default:
			d.failed = append(d.failed, target.Service)
		}
	}

	if deployErr == nil && len(d.failed) > 0 {
		return fmt.Errorf("the rollback did not bring %s to the previous digest", strings.Join(d.failed, ", "))
	}

	return deployErr
}

// result returns the services that reached their digest and those that did not.
func (d *rollbackDeployment) result() rollbackResult {
	d.mu.Lock()
	defer d.mu.Unlock()

	return rollbackResult{reached: slices.Clone(d.reached), failed: slices.Clone(d.failed)}
}

type rollbackResult struct {
	reached, failed []string
}

// finishRollback keeps the pins of the services that reached their digest and puts
// back the previous pins of the others: a pin to a digest that could not be
// deployed would break every later deployment. When no service stays pinned, the
// schedules the rollback paused resume, unless they changed since.
func (handler *Handler) finishRollback(stack *portainer.Stack, username string, result rollbackResult, previousPins map[string]portainer.StackImagePin, pausedSchedules map[int]int) {
	schedulePaused := len(pausedSchedules) > 0

	if err := handler.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		live, err := tx.Stack().Read(stack.ID)
		if err != nil {
			return err
		}

		if len(result.failed) > 0 {
			restorePins(live, result.failed, previousPins)
			if err := tx.Stack().Update(live.ID, live); err != nil {
				return err
			}
		}

		if len(result.reached) == 0 && schedulePaused {
			if err := resumeAutomaticImageSchedulesTx(tx, live, pausedSchedules); err != nil {
				return err
			}
			schedulePaused = false
		}

		writeImagePinActivityTx(tx, username, "image.rollback.finished", imagePinActivity{
			Services:       result.reached,
			Restored:       result.failed,
			SchedulePaused: schedulePaused,
		}, live)

		return nil
	}); err != nil {
		log.Warn().Err(err).Int("stack_id", int(stack.ID)).Msg("unable to settle the image pins after a rollback")
	}
}

// @id StackImagePinsClear
// @summary Clear the image digest pins of a stack
// @description Clear the digest pin of one service, or of every service, so that later deployments and
// @description image updates use the image of the stack file again. Nothing is redeployed. An extension
// @description image schedule a rollback switched to monitor-only stays so until it is changed.
// @description **Access policy**: restricted, same as updating the stack
// @tags stacks
// @security ApiKeyAuth
// @security jwt
// @produce json
// @param id path int true "Stack identifier"
// @param service query string false "Stack file service name to unpin; every service when omitted"
// @success 200 {object} stackImagePinsResponse "Success"
// @failure 400 "Invalid request"
// @failure 403 "Permission denied"
// @failure 404 "Stack or pin not found"
// @failure 409 "A deployment is in progress"
// @failure 500 "Server error"
// @router /stacks/{id}/image_pins [delete]
func (handler *Handler) stackImagePinsClear(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	stackID, err := request.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid stack identifier route variable", err)
	}

	service, _ := request.RetrieveQueryParameter(r, "service", true)

	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve info from request context", err)
	}

	var stack *portainer.Stack
	if err := handler.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		var httpErr *httperror.HandlerError
		stack, _, httpErr = handler.authorizeImagePinChangeTx(tx, r, portainer.StackID(stackID))
		if httpErr != nil {
			return httpErr
		}

		// A running rollback settles its pins when it ends
		if stack.Status == portainer.StackStatusDeploying {
			return httperror.Conflict("Unable to unpin the service", errors.New("Stack deployment is in progress; try again when it ends"))
		}

		var cleared []string
		if service == "" {
			cleared = slices.Sorted(maps.Keys(stack.ImagePins))
		} else if _, ok := stack.ImagePins[service]; ok {
			cleared = []string{service}
		} else {
			return httperror.NotFound("The service is not pinned", nil)
		}

		if len(cleared) == 0 {
			return nil
		}

		for _, name := range cleared {
			delete(stack.ImagePins, name)
		}
		if len(stack.ImagePins) == 0 {
			stack.ImagePins = nil
		}

		if err := tx.Stack().Update(stack.ID, stack); err != nil {
			return httperror.InternalServerError("Unable to persist the stack changes inside the database", err)
		}

		username := ""
		if user, err := tx.User().Read(securityContext.UserID); err == nil {
			username = user.Username
		}
		writeImagePinActivityTx(tx, username, "image.pin.cleared", imagePinActivity{Services: cleared}, stack)

		return nil
	}); err != nil {
		return response.TxErrorResponse(err)
	}

	return response.JSON(w, stackImagePinsResponse{ImagePins: pinsOrEmpty(stack.ImagePins)})
}

// authorizeImagePinChangeTx loads a Compose or Swarm stack the user may update, with the same
// checks as a redeploy.
func (handler *Handler) authorizeImagePinChangeTx(tx dataservices.DataStoreTx, r *http.Request, stackID portainer.StackID) (*portainer.Stack, *portainer.Endpoint, *httperror.HandlerError) {
	stack, err := tx.Stack().Read(stackID)
	if tx.IsErrObjectNotFound(err) {
		return nil, nil, httperror.NotFound("Unable to find a stack with the specified identifier inside the database", err)
	} else if err != nil {
		return nil, nil, httperror.InternalServerError("Unable to find a stack with the specified identifier inside the database", err)
	}

	if reviewErr := checkExtensionReview(tx, r, stack); reviewErr != nil {
		return nil, nil, reviewErr
	}

	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return nil, nil, httperror.InternalServerError("Unable to retrieve info from request context", err)
	}

	endpoint, err := tx.Endpoint().Endpoint(stack.EndpointID)
	if tx.IsErrObjectNotFound(err) {
		return nil, nil, httperror.NotFound("Unable to find the environment associated to the stack inside the database", err)
	} else if err != nil {
		return nil, nil, httperror.InternalServerError("Unable to find the environment associated to the stack inside the database", err)
	}

	if err := handler.requestBouncer.AuthorizedEndpointOperation(r, endpoint); err != nil {
		return nil, nil, httperror.Forbidden("Permission denied to access environment", err)
	}

	if stack.Type != portainer.DockerComposeStack && stack.Type != portainer.DockerSwarmStack {
		return nil, nil, httperror.BadRequest("Image pins require a Compose or Swarm stack", nil)
	}

	resourceControl, err := tx.ResourceControl().ResourceControlByResourceIDAndType(stackutils.ResourceControlID(stack.EndpointID, stack.Name), portainer.StackResourceControl)
	if err != nil {
		return nil, nil, httperror.InternalServerError("Unable to retrieve a resource control associated to the stack", err)
	}

	if access, err := handler.userCanAccessStack(securityContext, resourceControl); err != nil {
		return nil, nil, httperror.InternalServerError("Unable to verify user authorizations to validate stack access", err)
	} else if !access {
		return nil, nil, httperror.Forbidden("Access denied to resource", httperrors.ErrResourceAccessDenied)
	}

	if canManage, err := handler.userCanManageStacks(securityContext, endpoint); err != nil {
		return nil, nil, httperror.InternalServerError("Unable to verify user authorizations to validate stack management", err)
	} else if !canManage {
		errMsg := "Stack management is disabled for non-admin users"
		return nil, nil, httperror.Forbidden(errMsg, errors.New(errMsg))
	}

	return stack, endpoint, nil
}

// restorePins puts back the pins services had before a rollback.
func restorePins(stack *portainer.Stack, services []string, previous map[string]portainer.StackImagePin) {
	for _, service := range services {
		if pin, ok := previous[service]; ok {
			if stack.ImagePins == nil {
				stack.ImagePins = map[string]portainer.StackImagePin{}
			}
			stack.ImagePins[service] = pin
		} else {
			delete(stack.ImagePins, service)
		}
	}

	if len(stack.ImagePins) == 0 {
		stack.ImagePins = nil
	}
}

// pauseAutomaticImageSchedulesTx switches the automatic extension image schedules of the
// stack to monitor-only, so they do not move pinned services. It returns the version
// it set, by extension registration.
func pauseAutomaticImageSchedulesTx(tx dataservices.DataStoreTx, stack *portainer.Stack) (map[int]int, error) {
	records, err := tx.NativeExtension().ReadAll()
	if err != nil {
		return nil, err
	}

	paused := map[int]int{}
	for _, record := range records {
		if !record.PauseAutomaticImageSchedule(int(stack.EndpointID), int(stack.ID)) {
			continue
		}

		if err := tx.NativeExtension().Update(record.ID, &record); err != nil {
			return nil, err
		}
		paused[record.ID] = record.ImageSchedule(int(stack.EndpointID), int(stack.ID)).Version
	}

	return paused, nil
}

// resumeAutomaticImageSchedulesTx switches back the schedules a rollback paused,
// unless they changed since.
func resumeAutomaticImageSchedulesTx(tx dataservices.DataStoreTx, stack *portainer.Stack, paused map[int]int) error {
	for id, version := range paused {
		record, err := tx.NativeExtension().Read(id)
		if tx.IsErrObjectNotFound(err) {
			continue
		} else if err != nil {
			return err
		}

		if record.ResumeAutomaticImageSchedule(int(stack.EndpointID), int(stack.ID), version) {
			if err := tx.NativeExtension().Update(record.ID, record); err != nil {
				return err
			}
		}
	}

	return nil
}

type imagePinActivity struct {
	EnvironmentID int    `json:"environmentId"`
	StackID       int    `json:"stackId"`
	Stack         string `json:"stack"`
	// Services are the services pinned, or unpinned
	Services []string `json:"services"`
	// Restored are the services whose rollback failed: their previous pin is back
	Restored       []string `json:"restored,omitempty"`
	SchedulePaused bool     `json:"schedulePaused,omitempty"`
}

// writeImagePinActivityTx writes an Activity log entry for a pin change. It holds no secrets.
func writeImagePinActivityTx(tx dataservices.DataStoreTx, username, action string, activity imagePinActivity, stack *portainer.Stack) {
	activity.EnvironmentID = int(stack.EndpointID)
	activity.StackID = int(stack.ID)
	activity.Stack = stack.Name

	payload, err := json.Marshal(activity)
	if err != nil {
		return
	}

	if err := tx.ActivityLog().Create(&portainer.ActivityLog{
		Timestamp: time.Now().Unix(),
		Username:  username,
		Action:    action,
		Context:   updatehistory.ActivityContext,
		Payload:   base64.StdEncoding.EncodeToString(payload),
	}); err != nil {
		log.Warn().Err(err).Int("stack_id", int(stack.ID)).Msg("unable to write the image pin activity entry")
	}
}

func targetServices(targets []updatehistory.RollbackTarget) []string {
	services := make([]string, 0, len(targets))
	for _, target := range targets {
		services = append(services, target.Service)
	}

	return services
}

func pinsOrEmpty(pins map[string]portainer.StackImagePin) map[string]portainer.StackImagePin {
	if pins == nil {
		return map[string]portainer.StackImagePin{}
	}

	return pins
}

// selectedServicesDeployment limits a Compose deployment to some services.
type selectedServicesDeployment struct {
	deployments.StackDeploymentConfiger
	services []string
}

func (d selectedServicesDeployment) Deploy(ctx context.Context) error {
	return d.StackDeploymentConfiger.Deploy(stackutils.WithSelectedServices(ctx, d.services))
}
