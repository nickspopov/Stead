import { Icon } from "../ui/icons";

/** GoalMark labels the owner message that sets a goal. */
export function GoalMark() {
  return (
    <span class="goal-mark">
      <Icon name="flag" size={12} />
      Goal
    </span>
  );
}
