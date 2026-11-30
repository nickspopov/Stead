import { Button } from "../ui/Button";

/** SignOut ends this browser's session at the gateway (Settings, Connection). */
export function SignOut() {
  const signOut = async () => {
    await fetch("/logout", { method: "POST", credentials: "same-origin" });
    location.assign("/login");
  };
  return (
    <div class="form-row">
      <Button onClick={() => void signOut()}>Sign out of this browser</Button>
    </div>
  );
}
