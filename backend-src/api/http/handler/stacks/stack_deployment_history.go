package stacks

import (
	"encoding/base64"
	"net/http"
	"unicode/utf8"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/http/security"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"
)

// @id StackDeploymentHistory
// @summary List the deployment history of a stack
// @description List the recorded deployment attempts of a stack, newest first: what started each one, who
// @description started it, the Git commit and the hash of the declared stack files it deployed, and how it ended.
// @description At most 20 finished entries are kept per stack. Automated deployments that repeat the newest
// @description entry (same commit, files and result) are counted in its "repeats" instead of adding entries.
// @description The history follows the stack when it is migrated to another environment.
// @description **Access policy**: restricted
// @tags stacks
// @security ApiKeyAuth
// @security jwt
// @produce json
// @param id path int true "Stack identifier"
// @success 200 {array} portainer.StackDeployment "Success"
// @failure 400 "Invalid request"
// @failure 403 "Permission denied"
// @failure 404 "Stack not found"
// @failure 500 "Server error"
// @router /stacks/{id}/deployment_history [get]
func (handler *Handler) stackDeploymentHistory(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	stack, httpErr := handler.readableStack(r)
	if httpErr != nil {
		return httpErr
	}

	var entries []portainer.StackDeployment
	if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		entries, err = tx.StackDeployment().ReadByStack(stack.ID)

		return err
	}); err != nil {
		return httperror.InternalServerError("Unable to read the deployment history", err)
	}

	if entries == nil {
		entries = []portainer.StackDeployment{}
	}

	w.Header().Set("Cache-Control", "no-store")

	return response.JSON(w, entries)
}

type stackDeploymentFile struct {
	// Path of the file relative to the stack project
	Path string `json:"path" example:"docker-compose.yml"`
	// Content of the file as deployed, in the given encoding
	Content string `json:"content" example:"services:\n  web:\n    image: nginx"`
	// Encoding is "base64" for content that is not valid UTF-8, empty otherwise
	Encoding string `json:"encoding,omitempty" example:"base64" enums:"base64"`
}

type stackDeploymentFilesResponse struct {
	EntryID   portainer.StackDeploymentID `json:"entryId" example:"3"`
	FilesHash string                      `json:"filesHash" example:"sha256:4f2c..."`
	Files     []stackDeploymentFile       `json:"files"`
}

// @id StackDeploymentHistoryFiles
// @summary Retrieve the stored copy of the files a stack deployment used
// @description Get the declared stack files of one deployment history entry, as they were deployed.
// @description Files the stack files reference, such as .env, env_file, include or build contexts, are not part of the copy.
// @description **Access policy**: restricted, the same as reading the stack file
// @tags stacks
// @security ApiKeyAuth
// @security jwt
// @produce json
// @param id path int true "Stack identifier"
// @param entryId path int true "Deployment history entry identifier"
// @success 200 {object} stackDeploymentFilesResponse "Success"
// @failure 400 "Invalid request"
// @failure 403 "Permission denied"
// @failure 404 "Stack, entry or stored copy not found"
// @failure 500 "Server error"
// @router /stacks/{id}/deployment_history/{entryId}/files [get]
func (handler *Handler) stackDeploymentHistoryFiles(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	entryID, err := request.RetrieveNumericRouteVariableValue(r, "entryId")
	if err != nil {
		return httperror.BadRequest("Invalid deployment history entry identifier route variable", err)
	}

	stack, httpErr := handler.readableStack(r)
	if httpErr != nil {
		return httpErr
	}

	var entry *portainer.StackDeployment
	var files *portainer.StackDeploymentFiles
	if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		entry, err = tx.StackDeployment().Read(portainer.StackDeploymentID(entryID))
		if tx.IsErrObjectNotFound(err) || (err == nil && entry.StackID != stack.ID) {
			return httperror.NotFound("Unable to find the deployment history entry of this stack", err)
		} else if err != nil {
			return httperror.InternalServerError("Unable to read the deployment history entry", err)
		}

		if !entry.FilesStored {
			return httperror.NotFound("No copy of the files of this deployment is stored", nil)
		}

		files, err = tx.StackDeployment().ReadFiles(stack.ID, entry.FilesHash)
		if tx.IsErrObjectNotFound(err) {
			return httperror.NotFound("No copy of the files of this deployment is stored", err)
		} else if err != nil {
			return httperror.InternalServerError("Unable to read the stored files of the deployment", err)
		}

		return nil
	}); err != nil {
		return response.TxErrorResponse(err)
	}

	result := stackDeploymentFilesResponse{EntryID: entry.ID, FilesHash: files.FilesHash, Files: make([]stackDeploymentFile, 0, len(files.Files))}
	for _, file := range files.Files {
		item := stackDeploymentFile{Path: file.Path, Content: string(file.Content)}
		if !utf8.Valid(file.Content) {
			// JSON strings would replace the invalid bytes; keep them exact
			item.Content, item.Encoding = base64.StdEncoding.EncodeToString(file.Content), "base64"
		}
		result.Files = append(result.Files, item)
	}

	// Stack files can hold literal credentials
	w.Header().Set("Cache-Control", "no-store")

	return response.JSON(w, result)
}

// readableStack returns the stack of the request's "id" route variable when the
// user may read it and its files, as for GET /stacks/{id}/file.
func (handler *Handler) readableStack(r *http.Request) (*portainer.Stack, *httperror.HandlerError) {
	stackID, err := request.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil {
		return nil, httperror.BadRequest("Invalid stack identifier route variable", err)
	}

	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return nil, httperror.InternalServerError("Unable to retrieve info from request context", err)
	}

	var stack *portainer.Stack
	var endpoint *portainer.Endpoint
	if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		stack, err = tx.Stack().Read(portainer.StackID(stackID))
		if tx.IsErrObjectNotFound(err) {
			return httperror.NotFound("Unable to find a stack with the specified identifier inside the database", err)
		} else if err != nil {
			return httperror.InternalServerError("Unable to find a stack with the specified identifier inside the database", err)
		}

		endpoint, err = tx.Endpoint().Endpoint(stack.EndpointID)
		if tx.IsErrObjectNotFound(err) {
			// An orphaned stack: only administrators see it
			if securityContext.IsAdmin {
				endpoint = nil
				return nil
			}

			return httperror.NotFound("Unable to find an environment with the specified identifier inside the database", err)
		} else if err != nil {
			return httperror.InternalServerError("Unable to find an environment with the specified identifier inside the database", err)
		}

		return nil
	}); err != nil {
		return nil, response.TxErrorResponse(err)
	}

	if endpoint == nil {
		return stack, nil
	}

	if err := handler.requestBouncer.AuthorizedEndpointOperation(r, endpoint); err != nil {
		return nil, httperror.Forbidden("Permission denied to access environment", err)
	}

	switch stack.Type {
	case portainer.DockerComposeStack, portainer.DockerSwarmStack:
		if _, httpErr := handler.authorizeDockerStackRead(securityContext, stack); httpErr != nil {
			return nil, httpErr
		}
	case portainer.KubernetesStack:
		if httpErr := handler.authorizeKubernetesStackRead(securityContext, endpoint, stack); httpErr != nil {
			return nil, httpErr
		}
	default:
		return nil, httperror.Forbidden("Access denied to resource", nil)
	}

	return stack, nil
}
