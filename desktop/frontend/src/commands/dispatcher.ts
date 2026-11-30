// The command dispatcher shared by slash commands, the ⌘K palette and buttons.
// Feature modules register the commands they back; a command whose capability
// is missing from Info.capabilities is not available.

import { signal } from "@preact/signals";

export interface CommandContext {
  profileId: string;
  conversationId?: string;
}

export interface Command {
  id: string;
  title: string;
  /** Info.capabilities entry the command needs, e.g. "model.set". */
  capability?: string;
  shortcut?: string;
  run: (args: string, context: CommandContext) => void | Promise<void>;
}

export const commands = signal<ReadonlyMap<string, Command>>(new Map());

/** register adds or replaces a command and returns its unregister function. */
export function register(command: Command): () => void {
  commands.value = new Map(commands.value).set(command.id, command);
  return () => {
    if (commands.value.get(command.id) === command) {
      const next = new Map(commands.value);
      next.delete(command.id);
      commands.value = next;
    }
  };
}

export function enabled(command: Command, capabilities: readonly string[]): boolean {
  return !command.capability || capabilities.includes(command.capability);
}

/** available returns the registered command id if it can run, else undefined. */
export function available(id: string, capabilities: readonly string[]): Command | undefined {
  const command = commands.value.get(id);
  return command && enabled(command, capabilities) ? command : undefined;
}

/** dispatch runs an available command; it returns false when there is none. */
export function dispatch(id: string, args: string, context: CommandContext, capabilities: readonly string[]): boolean {
  const command = available(id, capabilities);
  if (!command) {
    return false;
  }
  void command.run(args, context);
  return true;
}
