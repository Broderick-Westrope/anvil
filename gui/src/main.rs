//! `anvil-gui [rune flags]`: watches every Anvil host under the data dir (`ANVIL_GLOBAL_DATA`
//! honoured). Rune's headless flags work, e.g. `anvil-gui --scene queue --snap out.png`. Started
//! by an agent (or with `ANVIL_GUI_NO_OPEN=1`) its window opens without taking focus and it opens
//! no other apps (`actions::keeps_apps_shut`).

fn main() {
    let app = anvil_gui::app::app().args(std::env::args().skip(1));
    if anvil_gui::actions::keeps_apps_shut(|name| std::env::var(name).ok()) {
        app.open_inactive().run();
    } else {
        app.run();
    }
}
