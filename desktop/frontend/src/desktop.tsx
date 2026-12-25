// Entry of the desktop window (index.html): Wails has put window.go and
// window.runtime in place before this module runs.
import { installDesktopBoardWindows } from "./board/desktop-opener";
import { installNotifications } from "./notifications";
import { boot } from "./main";
import { installSignIn } from "./signin";
import { slots } from "./shell/slots";
import { endVoice } from "./voice/controller";
import { VoiceControls, VoicePanel } from "./voice/panel";

slots.voice = { controls: VoiceControls, panel: VoicePanel, end: endVoice };

installDesktopBoardWindows();
installNotifications();
installSignIn();
boot(document.getElementById("app")!);
