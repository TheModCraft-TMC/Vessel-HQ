package nativeextensions

// ImageAutomation is an opt-in host job, bound to one approved extension and stack.
// ConfiguredBy is revalidated as an administrator before every run.
type ImageAutomation struct {
	Version         int    `json:"version"`
	Enabled         bool   `json:"enabled"`
	Mode            string `json:"mode"`
	IntervalMinutes int    `json:"intervalMinutes"`
	EnvironmentID   int    `json:"environmentId"`
	StackID         int    `json:"stackId"`
	ConfiguredBy    int    `json:"configuredBy"`
	LastCheck       int64  `json:"lastCheck"`
	LastOutcome     string `json:"lastOutcome"`
	// NotifyConfigured reports whether a webhook target is stored for this
	// schedule. The target itself is host-only, see ImageNotification.
	NotifyConfigured bool `json:"notifyConfigured"`
	// NotifyNeedsConfiguration reports that the schedule had a webhook target
	// that a backup left out (see StripNotificationTargets). It stays set
	// until an administrator enters a target or removes the webhook.
	NotifyNeedsConfiguration bool `json:"notifyNeedsConfiguration,omitempty"`
}

func (p ImageAutomation) Valid() bool {
	return (p.Mode == "monitor-only" || p.Mode == "automatic") && p.IntervalMinutes >= 5 && p.IntervalMinutes <= 1440 && p.EnvironmentID > 0 && p.StackID > 0
}

// ImageSchedules exposes policies persisted before and after multi-stack scheduling.
func (r Record) ImageSchedules() []ImageAutomation {
	if r.ImageAutomation != nil && len(r.ImageAutomations) == 0 {
		return []ImageAutomation{*r.ImageAutomation}
	}
	return r.ImageAutomations
}

func (r Record) ImageSchedule(environmentID, stackID int) *ImageAutomation {
	for _, policy := range r.ImageSchedules() {
		if policy.EnvironmentID == environmentID && policy.StackID == stackID {
			return &policy
		}
	}
	return nil
}

func (r *Record) SetImageSchedule(policy ImageAutomation) {
	r.ImageAutomations = r.ImageSchedules()
	r.ImageAutomation = nil
	for i, current := range r.ImageAutomations {
		if current.EnvironmentID == policy.EnvironmentID && current.StackID == policy.StackID {
			r.ImageAutomations[i] = policy
			return
		}
	}
	r.ImageAutomations = append(r.ImageAutomations, policy)
}

func (r *Record) DisableImageSchedules() {
	if r.ImageAutomation != nil {
		r.ImageAutomation.Enabled = false
		r.ImageAutomation.Version++
	}
	for i := range r.ImageAutomations {
		r.ImageAutomations[i].Enabled = false
		r.ImageAutomations[i].Version++
	}
}

// PauseAutomaticImageSchedule switches the stack's automatic image schedule to
// monitor-only, for example after a rollback pinned a service. The new version
// revokes automatic runs already bound to the old one. It reports whether it
// changed anything.
func (r *Record) PauseAutomaticImageSchedule(environmentID, stackID int) bool {
	policy := r.ImageSchedule(environmentID, stackID)
	if policy == nil || !policy.Enabled || policy.Mode != "automatic" {
		return false
	}

	policy.Mode = "monitor-only"
	policy.Version++
	r.SetImageSchedule(*policy)

	return true
}

// ResumeAutomaticImageSchedule switches a schedule PauseAutomaticImageSchedule
// paused back to automatic, unless it changed since: pausedVersion is the
// version the pause set. It reports whether it changed anything.
func (r *Record) ResumeAutomaticImageSchedule(environmentID, stackID, pausedVersion int) bool {
	policy := r.ImageSchedule(environmentID, stackID)
	if policy == nil || policy.Version != pausedVersion || policy.Mode != "monitor-only" {
		return false
	}

	policy.Mode = "automatic"
	policy.Version++
	r.SetImageSchedule(*policy)

	return true
}
