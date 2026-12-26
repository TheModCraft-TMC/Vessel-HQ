package migrator

import (
	"fmt"

	"github.com/rs/zerolog/log"
)

// stripSnapshotContainerEnv_2_45_0 rewrites stored snapshots so they lose the container
// environment values older versions kept (#408). DockerContainerSnapshot no longer has
// an Env field, so reading and writing a snapshot back drops them. Snapshots of offline
// environments are not refreshed, so they would otherwise keep the values indefinitely
func (m *Migrator) stripSnapshotContainerEnv_2_45_0() error {
	log.Info().Msg("removing container environment values from stored Docker snapshots")

	snapshots, err := m.snapshotService.ReadAll()
	if err != nil {
		return fmt.Errorf("failed to read snapshots: %w", err)
	}

	for i := range snapshots {
		if snapshots[i].Docker == nil || len(snapshots[i].Docker.SnapshotRaw.Containers) == 0 {
			continue
		}

		if err := m.snapshotService.Update(snapshots[i].EndpointID, &snapshots[i]); err != nil {
			return fmt.Errorf("failed to rewrite snapshot of environment %d: %w", snapshots[i].EndpointID, err)
		}
	}

	return nil
}
