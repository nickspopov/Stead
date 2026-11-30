// Wiring of jobs: the entry calls installJobs() once. The Now page renders them.

import { onUpdate } from "../bridge/events";
import { jobsEnvelope } from "./state";

/** installJobs keeps loaded job lists fresh on job and run events; returns the uninstall function. */
export function installJobs(): () => void {
  return onUpdate(jobsEnvelope);
}
