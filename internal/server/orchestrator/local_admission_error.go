package orchestrator

import "errors"

// isLocalAdmissionError identifies local rejections before dispatch.
// They must not penalize upstream performance, credentials, circuit health, or
// cooldown. Their retry/failover and execution-persistence policies may differ:
// plugin overload stops failover and precedes creation of this attempt's record;
// channel queue, credit or RPM rejection can fail over and has a record to finish.
func isLocalAdmissionError(err error) bool {
	_, quotaRejected := errors.AsType[*QuotaExhaustedError](err)
	return quotaRejected || isChannelQueueError(err) || isLocalRPMExhaustedError(err) || isPluginOverloaded(err)
}
