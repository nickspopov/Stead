// The sheets of this item. The shell has no overlay slot, so both the header
// actions and the Work section render this; only one of them is on screen.

import { StopSheet, stopSheet } from "../stop/sheet";
import { QueueCancelSheet, queueSheet } from "./cancel-queued";

export function WorkSheets() {
  const stop = stopSheet.value;
  const queue = queueSheet.value;
  return (
    <>
      {stop && <StopSheet key={stop.requestID} sheet={stop} />}
      {queue && <QueueCancelSheet key={queue.requestID} sheet={queue} />}
    </>
  );
}
