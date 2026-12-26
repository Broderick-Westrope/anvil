//! Renders each scene headlessly with Rune's `--snap`, the fixture model standing in for live
//! hosts. The images land in `target/snapshots/` for a person to look at.

use std::path::PathBuf;
use std::process::Command;

fn snap(scene: &str, at: &[&str]) -> PathBuf {
    let dir = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).parent().unwrap().join("snapshots");
    std::fs::create_dir_all(&dir).unwrap();
    let out = dir.join(format!("{scene}.png"));
    let _ = std::fs::remove_file(&out);
    let status = Command::new(env!("CARGO_BIN_EXE_anvil-gui"))
        .args(["--scene", scene])
        .args(at)
        .arg("--snap")
        .arg(&out)
        .env("ANVIL_GLOBAL_DATA", dir.join("no-anvil-here"))
        .status()
        .unwrap();
    assert!(status.success(), "{scene}: {status}");
    out
}

#[test]
fn every_scene_renders_a_full_window() {
    for scene in [
        "queue",
        "lead",
        "permission",
        "kinds",
        "ask",
        "ask-plain",
        "failed",
        "working",
        "stopped",
        "done",
        "done-multi",
        "done-mermaid",
        "done-read",
        "done-feedback",
        "failed-steer",
        "question-long",
        "question-structured",
        "question-edit",
        "permission-followup",
        "answer-held",
        "cost",
        "palette",
        "palette-steer",
        "keys",
        "settings",
        "chief",
        "chief-discuss",
        "handled",
        "handled-long",
        "home",
        "zoomed",
        "home-attachments",
        "home-markdown",
        "home-quote",
        "lead-quote",
        "home-compaction",
        "home-quiet",
        "home-closed-sheet",
        "lead-timeline",
        "lead-page-working",
        "lead-page-done",
        "lead-page-closed",
        "today",
        "today-sheet",
        "away-selected",
        "empty",
    ] {
        let at: &[&str] = if scene.ends_with("-quote") { &["--at", "0.5"] } else { &[] };
        let png = std::fs::read(snap(scene, at)).unwrap();
        assert_eq!(&png[1..4], b"PNG", "{scene}");
        let width = u32::from_be_bytes(png[16..20].try_into().unwrap());
        let height = u32::from_be_bytes(png[20..24].try_into().unwrap());
        assert!(width >= 1440 && height >= 900, "{scene}: {width}x{height}");
    }
}
