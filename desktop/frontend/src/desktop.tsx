// Entry of the desktop window (index.html): Wails has put window.go and
// window.runtime in place before this module runs.
import { boot } from "./main";

boot(document.getElementById("app")!);
