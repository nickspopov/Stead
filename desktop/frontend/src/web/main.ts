// Entry of the web page served by the daemon's gateway (web.html). The web App
// must be on window before boot; the app modules have no import-time effects
// on window.go or window.runtime.
import { boot } from "../main";
import { boardLinkHost } from "../board/link";
import { mediaRoot } from "../media/url";
import { slots } from "../shell/slots";
import { installWeb } from "./host";
import { endVoice } from "../voice/controller";
import { VoiceControls, VoicePanel } from "../voice/panel";
import { SignOut } from "./signout";

installWeb();
boardLinkHost.mode = "web";
mediaRoot.of = (profileId) => `/v1/profiles/${encodeURIComponent(profileId)}`;
slots.connection = SignOut;
slots.voice = { controls: VoiceControls, panel: VoicePanel, end: endVoice };
boot(document.getElementById("app")!);
