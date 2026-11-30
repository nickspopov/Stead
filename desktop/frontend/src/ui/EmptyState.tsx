// EmptyState (spec §4.4): 48 px mark, display title, one line, one primary
// action and at most three ghost suggestions.
import { Button } from "./Button";
import { Mark, type MarkState } from "./Mark";

type Action = { label: string; onClick: () => void; shortcut?: string };

export function EmptyState({ title, line, primary, suggestions = [], state }: { title: string; line?: string; primary?: Action; suggestions?: Action[]; state?: MarkState }) {
  return (
    <div class="empty">
      <Mark size={48} state={state} />
      <h2>{title}</h2>
      {line && <p>{line}</p>}
      {(primary || suggestions.length > 0) && (
        <div class="acts">
          {primary && (
            <Button variant="primary" onClick={primary.onClick}>
              {primary.label}
              {primary.shortcut && <span class="kbd">{primary.shortcut}</span>}
            </Button>
          )}
          {suggestions.slice(0, 3).map((s) => (
            <Button variant="ghost" onClick={s.onClick}>
              {s.label}
              {s.shortcut && <span class="kbd">{s.shortcut}</span>}
            </Button>
          ))}
        </div>
      )}
    </div>
  );
}
