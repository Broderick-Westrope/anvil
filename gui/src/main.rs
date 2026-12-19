//! `anvil-gui [rune flags]`: watches every Anvil host under the data dir (`ANVIL_GLOBAL_DATA`
//! honoured). Rune's headless flags work, e.g. `anvil-gui --scene queue --snap out.png`.

fn main() {
    anvil_gui::app::app().args(std::env::args().skip(1)).run();
}
