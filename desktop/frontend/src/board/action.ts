// Reads the daemon's board action input: "[board action: LABEL] (SCOPE board "TITLE", revision N)\nJSON".
export interface BoardAction {
  label: string;
  origin: string;
  payload: string;
}

const pattern = /^\[board action: (.+?)\] \(((?:conversation|global(?::[^ ]+)?) board ".*", revision \d+)\)\n([\s\S]*)$/;

export function parseBoardAction(text: string | undefined): BoardAction | null {
  const m = pattern.exec(text ?? "");
  return m ? { label: m[1], origin: m[2], payload: m[3] } : null;
}
