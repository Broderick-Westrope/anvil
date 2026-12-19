//! The window: the attention queue on the left, the focus sheet in the middle and the lead list
//! by chief on the right, laid out after the blend mockup. Read-only: rows select, nothing sends.

use rune::{Color, Cx, El, Icon, ScrollSpec, col, el, icon, row, text};

use crate::api::{Lead, LeadChange, Permission, Question};
use crate::app::State;
use crate::model::{self, Conn, Group, GroupKind, Item, Kind, LeadRow, Target};
use crate::theme::{self, Palette, mono, sans, serif};

pub fn view(s: &State, _cx: &mut Cx<State>) -> El {
    let p = theme::palette();
    row().w_full().h_full().fill(p.side).child(queue_pane(s, &p)).child(focus_pane(s, &p)).child(leads_pane(s, &p))
}

fn queue_pane(s: &State, p: &Palette) -> El {
    let brand = row()
        .w_full()
        .items_center()
        .justify_between()
        .px(20.0)
        .pt(18.0)
        .pb(6.0)
        .child(text("anvil").font(serif(19.0, 600.0)).color(p.ink))
        .child(text("read-only").font(sans(12.0, 500.0)).color(p.ink4));
    let mut list = col().w_full().pb(24.0);
    let groups = model::queue(&s.model);
    if groups.is_empty() {
        list = list.child(text("Nothing needs you").font(sans(13.0, 400.0)).color(p.ink4).px(20.0).pt(24.0));
    }
    for (index, group) in groups.iter().enumerate() {
        list = list.child(group_header(group, index == 0, p));
        for item in &group.items {
            list = list.child(queue_row(s, item, p));
        }
    }
    col()
        .key("queue")
        .w(theme::QUEUE_WIDTH)
        .h_full()
        .child(brand)
        .child(col().key("queue-scroll").w_full().grow(1.0).scroll(ScrollSpec::default()).child(list))
        .child(hosts_footer(s, p))
}

fn group_header(group: &Group, first: bool, p: &Palette) -> El {
    let count = if group.kind == GroupKind::NeedsYou { p.accent } else { p.ink4 };
    row()
        .key(format!("group-{}", group.kind.title()))
        .items_center()
        .gap(8.0)
        .px(20.0)
        .pt(if first { 16.0 } else { 32.0 })
        .pb(8.0)
        .child(text(group.kind.title()).font(sans(13.0, 600.0)).color(p.ink2))
        .child(text(group.items.len().to_string()).font(sans(13.0, 600.0)).color(count))
}

fn target_key(target: &Target) -> String {
    match target {
        Target::Question(id) => format!("question-{id}"),
        Target::Permission(id) => format!("permission-{id}"),
        Target::Lead(id) => format!("lead-{id}"),
    }
}

fn kind_icon(kind: Kind, p: &Palette) -> (&'static Icon, Color) {
    match kind {
        Kind::Question => (&theme::HELP, p.accent),
        Kind::Permission => (&theme::SHIELD, p.accent),
        Kind::Failed => (&theme::X_CIRCLE, p.bad),
        Kind::Review => (&theme::DONE, p.ink3),
        Kind::WaitingOnLead => (&theme::HELP, p.ink4),
        Kind::Working => (&theme::DOT, p.ink4),
    }
}

/// A queue row. The selected one takes the sheet's colour and runs into it, like a tab joining
/// its page.
fn queue_row(s: &State, item: &Item, p: &Palette) -> El {
    let selected = s.selected.as_ref() == Some(&item.target);
    let (glyph, tint) = kind_icon(item.kind, p);
    let target = item.target.clone();
    let age = model::age(s.now, item.since);
    let mut shape = row().key(format!("row-{}", target_key(&item.target))).ml(8.0).pl(12.0).pr(20.0).gap(10.0);
    if selected {
        shape = shape.fill(p.page).corners([12.0, 0.0, 0.0, 12.0]);
    }
    let shape = shape.on_press(move |s: &mut State| s.selected = Some(target.clone()));

    if item.kind == Kind::Working {
        return shape
            .h(28.0)
            .items_center()
            .child(icon(glyph, 16.0).color(tint))
            .child(text(item.handle.clone()).font(sans(13.0, 500.0)).color(p.ink2))
            .child(text(item.text.clone()).font(sans(12.5, 400.0)).color(p.ink4).truncate().grow(1.0).min_w(0.0))
            .child(text(age).font(sans(12.5, 400.0)).color(p.ink4));
    }

    let mut head = row()
        .w_full()
        .items_center()
        .gap(8.0)
        .child(text(item.handle.clone()).font(sans(14.0, 600.0)).color(if item.kind == Kind::WaitingOnLead { p.ink3 } else { p.ink }));
    if !item.badge.is_empty() {
        head = head.child(text(item.badge.clone()).font(sans(12.5, 400.0)).color(p.ink3));
    }
    if !item.topic.is_empty() {
        head = head.child(text(item.topic.clone()).font(sans(12.5, 400.0)).color(p.ink4).truncate().min_w(0.0));
    }
    head = head.child(el().grow(1.0));
    if item.unseen {
        head = head.child(icon(&theme::DOT, 12.0).color(p.accent));
    }
    head = head.child(text(age).font(sans(12.5, 400.0)).color(p.ink4));
    let vertical = if item.kind == Kind::Review { 8.0 } else { 12.0 };
    shape.items_start().py(vertical).child(col().pt(2.0).child(icon(glyph, 16.0).color(tint))).child(
        col()
            .grow(1.0)
            .min_w(0.0)
            .gap(2.0)
            .child(head)
            .child(text(item.text.clone()).font(serif(15.0, 400.0).lh(20.0)).color(p.ink2).wrap().max_lines(2)),
    )
}

fn hosts_footer(s: &State, p: &Palette) -> El {
    let mut footer = col().key("hosts").w_full().px(20.0).py(12.0).gap(4.0);
    if s.model.hosts.is_empty() {
        let dir = s.data_dir.as_ref().map(|dir| dir.display().to_string()).unwrap_or_default();
        footer = footer.child(text("No Anvil hosts running").font(sans(12.5, 500.0)).color(p.ink3));
        if !dir.is_empty() {
            footer = footer.child(text(dir).font(mono(11.5)).color(p.ink4).truncate());
        }
        return footer;
    }
    for (id, host) in &s.model.hosts {
        let (status, tint) = match &host.conn {
            Conn::Connecting => ("connecting".to_string(), p.ink4),
            Conn::Live => (if host.chief_ids().is_empty() { "live" } else { "chief" }.to_string(), p.ok),
            Conn::Lost(why) => (format!("reconnecting: {why}"), p.bad),
            Conn::Refused(why) => (why.clone(), p.bad),
        };
        let dir = host.endpoint.working_dir.rsplit('/').find(|part| !part.is_empty()).unwrap_or(id).to_string();
        footer = footer.child(
            row()
                .key(format!("host-{id}"))
                .items_center()
                .gap(6.0)
                .label(host.endpoint.working_dir.clone())
                .child(icon(&theme::DOT, 12.0).color(tint))
                .child(text(dir).font(sans(12.5, 500.0)).color(p.ink3))
                .child(text(status).font(sans(12.0, 400.0)).color(p.ink4).truncate().min_w(0.0)),
        );
    }
    footer
}

fn focus_pane(s: &State, p: &Palette) -> El {
    let body = match &s.selected {
        Some(Target::Question(id)) => s.model.question(*id).map(|q| question_focus(s, q, p)),
        Some(Target::Permission(id)) => s.model.permission(id).map(|perm| permission_focus(s, perm, p)),
        Some(Target::Lead(id)) => s.model.lead(id).map(|lead| lead_focus(s, lead, p)),
        None => None,
    };
    let body = body.unwrap_or_else(|| {
        col().w_full().pt(120.0).items_center().child(text("Select a row to see it here").font(serif(17.0, 400.0)).color(p.ink4))
    });
    let page = col().w_full().max_w(720.0).px(56.0).pt(40.0).pb(80.0).child(body);
    col()
        .key("focus")
        .grow(1.0)
        .min_w(0.0)
        .h_full()
        .my(8.0)
        .fill(p.page)
        .radius(16.0)
        .child(col().key("focus-scroll").w_full().grow(1.0).items_center().scroll(ScrollSpec::default()).child(page))
}

fn kind_line(glyph: &'static Icon, word: &str, tint: Color, p: &Palette) -> El {
    row()
        .items_center()
        .gap(8.0)
        .pb(14.0)
        .child(icon(glyph, 16.0).color(tint))
        .child(text(word.to_string()).font(sans(13.0, 500.0)).color(p.ink3))
}

fn title(content: String, p: &Palette) -> El {
    text(content).key("focus-title").font(serif(32.0, 450.0).lh(38.0)).color(p.ink).wrap()
}

fn subtitle(content: String, p: &Palette) -> El {
    text(content).font(sans(13.0, 400.0)).color(p.ink3).pt(10.0).wrap()
}

fn prose(content: &str, p: &Palette) -> El {
    let mut out = col().w_full().gap(14.0).pt(28.0);
    for paragraph in content.split("\n\n").map(str::trim).filter(|para| !para.is_empty()) {
        out = out.child(text(paragraph.to_string()).font(serif(17.0, 400.0).lh(27.0)).color(p.ink2).wrap());
    }
    out
}

fn section(name: &str, p: &Palette) -> El {
    text(name.to_string()).font(sans(13.0, 600.0)).color(p.ink2).pt(32.0).pb(10.0)
}

fn read_only_note(content: &str, p: &Palette) -> El {
    text(content.to_string()).font(sans(12.5, 400.0)).color(p.ink4).pt(40.0).wrap()
}

fn question_focus(s: &State, q: &Question, p: &Palette) -> El {
    let lead = s.model.lead(&q.lead_id);
    let (head, rest) = match q.body.split_once("\n\n") {
        Some((head, rest)) => (head.trim().to_string(), rest.to_string()),
        None => (q.body.trim().to_string(), String::new()),
    };
    let handle = if q.handle.is_empty() { lead.map(|l| l.handle.clone()).unwrap_or_default() } else { q.handle.clone() };
    let mut about = vec![format!("@{handle}")];
    if let Some(lead) = lead {
        about.push(model::label(lead));
    }
    let topic = s.model.topic(&q.chief_id);
    if !topic.is_empty() {
        about.push(topic);
    }
    let asked = model::age(s.now, q.created_at);
    if !asked.is_empty() {
        about.push(format!("asked {asked} ago"));
    }

    let mut out = col()
        .key("focus-question")
        .w_full()
        .child(kind_line(&theme::HELP, "Question", p.accent, p))
        .child(title(head, p))
        .child(subtitle(about.join(" · "), p));
    if !rest.is_empty() {
        out = out.child(prose(&rest, p));
    }
    if !q.proposal.is_empty() {
        let mut card = col()
            .key("proposal")
            .w_full()
            .mt(32.0)
            .padding(22.0)
            .gap(8.0)
            .fill(p.wash)
            .radius(12.0)
            .child(text("The chief proposes").font(sans(13.0, 600.0)).color(p.ink2));
        if let Some(chief) = q.chief.as_ref().filter(|chief| !chief.reason.is_empty()) {
            card = card.child(text(format!("Unsure: {}", chief.reason)).font(sans(12.5, 400.0)).color(p.ink3).wrap());
        }
        out = out.child(card.child(text(q.proposal.clone()).font(serif(19.0, 400.0).lh(27.0)).color(p.ink).wrap().pt(4.0)));
    }
    if q.answer_sent_at > 0 {
        out = out.child(subtitle(format!("You answered {} ago; waiting on @{handle} to read it.", model::age(s.now, q.answer_sent_at)), p));
    }
    out.child(read_only_note("Read-only for now: answer from the TUI or the chief.", p))
}

fn permission_focus(s: &State, perm: &Permission, p: &Palette) -> El {
    let lead = s.model.lead(&perm.session_id).or_else(|| s.model.lead(&perm.root_session_id));
    let headline = if perm.description.is_empty() { format!("{} wants permission", perm.tool_name) } else { perm.description.clone() };
    let mut about = vec![perm.tool_name.clone()];
    if let Some(lead) = lead {
        about.push(format!("@{}", lead.handle));
        about.push(model::label(lead));
    }
    let mut out = col()
        .key("focus-permission")
        .w_full()
        .child(kind_line(&theme::SHIELD, "Permission", p.accent, p))
        .child(title(headline, p))
        .child(subtitle(about.join(" · "), p));
    let mut detail = col().w_full().mt(28.0).padding(18.0).gap(6.0).fill(p.wash).radius(12.0);
    if !perm.input.is_empty() {
        detail = detail.child(text(perm.input.clone()).font(mono(12.5)).color(p.ink).wrap());
    }
    if !perm.path.is_empty() {
        detail = detail.child(text(perm.path.clone()).font(mono(12.0)).color(p.ink3).wrap());
    }
    out = out.child(detail);
    out.child(read_only_note("Read-only for now: allow or deny it in the window that asked.", p))
}

fn state_word(state: &str) -> &'static str {
    match state {
        "working" => "Working",
        "error" => "Failed",
        "done" => "Done",
        "interrupted" => "Interrupted",
        "idle" => "Idle",
        "closed" => "Closed",
        _ => "Lead",
    }
}

fn state_look(state: &str, p: &Palette) -> (&'static Icon, Color) {
    match state {
        "working" => (&theme::DOT, p.accent),
        "error" => (&theme::X_CIRCLE, p.bad),
        "done" => (&theme::DONE, p.ok),
        _ => (&theme::RING, p.ink3),
    }
}

fn lead_focus(s: &State, lead: &Lead, p: &Palette) -> El {
    let (glyph, tint) = state_look(&lead.display_state, p);
    let chief = s.model.chiefs().get(&lead.chief_session_id).map(|chief| chief.name()).unwrap_or_else(|| "a chief no host lists".into());
    let mut about = vec![format!("@{}", lead.handle), format!("under {chief}")];
    let since = model::age(s.now, lead.state_since);
    if !since.is_empty() {
        about.push(format!("{} for {since}", state_word(&lead.display_state).to_lowercase()));
    }
    if lead.cost > 0.0 {
        about.push(format!("${:.2}", lead.cost));
    }
    let mut out = col()
        .key("focus-lead")
        .w_full()
        .child(kind_line(glyph, state_word(&lead.display_state), tint, p))
        .child(title(model::label(lead), p))
        .child(subtitle(about.join(" · "), p));
    if let Some(activity) = lead.current_activity.as_ref().filter(|a| !a.tool.is_empty()) {
        out = out.child(
            row()
                .pt(20.0)
                .gap(8.0)
                .items_center()
                .child(text("Now").font(sans(13.0, 500.0)).color(p.ink3))
                .child(text(activity.tool.clone()).font(mono(12.5)).color(p.ink2)),
        );
    }
    if lead.runs_elsewhere {
        out = out.child(subtitle("Another Anvil process runs this lead's call.".into(), p));
    }
    if lead.unseen {
        out = out.child(subtitle("Finished since you last opened it.".into(), p));
    }
    if !lead.changes.is_empty() {
        out = out.child(section("Changes", p));
        for (index, change) in lead.changes.iter().enumerate() {
            out = out.child(change_card(change, index, p));
        }
    }
    let open: Vec<&Question> =
        s.model.questions().filter(|q| q.lead_id == lead.session_id && (q.state == "open" || q.state == "proposed")).collect();
    if !open.is_empty() {
        out = out.child(section("Questions", p));
        for q in open {
            let target = Target::Question(q.question_id);
            out = out.child(
                row()
                    .key(format!("lead-question-{}", q.question_id))
                    .w_full()
                    .gap(10.0)
                    .py(6.0)
                    .items_start()
                    .child(col().pt(2.0).child(icon(&theme::HELP, 16.0).color(p.accent)))
                    .child(
                        text(q.body.lines().next().unwrap_or_default().to_string())
                            .font(serif(16.0, 400.0))
                            .color(p.ink2)
                            .wrap()
                            .grow(1.0)
                            .min_w(0.0),
                    )
                    .on_press(move |s: &mut State| s.selected = Some(target.clone())),
            );
        }
    }
    out.child(read_only_note("Read-only for now: message or close the lead from the TUI.", p))
}

fn pr_look(change: &LeadChange, p: &Palette) -> (&'static Icon, Color, String) {
    match &change.pr {
        Some(pr) if pr.state == "merged" => (&theme::PR_MERGED, p.merged, format!("#{} merged", pr.number)),
        Some(pr) if pr.state == "closed" => (&theme::PR_CLOSED, p.bad, format!("#{} closed without merge", pr.number)),
        Some(pr) if pr.draft => (&theme::PR_DRAFT, p.ink3, format!("#{} draft", pr.number)),
        Some(pr) => (&theme::PR, p.ok, format!("#{} open", pr.number)),
        None if change.unpushed.is_some_and(|n| n > 0) || change.ahead.is_none() => {
            (&theme::BRANCH, p.ink3, "Local only · not pushed".into())
        }
        None => (&theme::BRANCH, p.ink3, "Pushed, no PR".into()),
    }
}

fn change_card(change: &LeadChange, index: usize, p: &Palette) -> El {
    let (glyph, tint, state) = pr_look(change, p);
    let mut head =
        row().w_full().items_center().gap(8.0).child(icon(glyph, 16.0).color(tint)).child(text(state).font(sans(13.0, 600.0)).color(tint));
    if let Some(checks) = change.pr.as_ref().map(|pr| pr.checks.as_str()).filter(|c| !c.is_empty()) {
        let look = match checks {
            "success" => p.ok,
            "failure" => p.bad,
            _ => p.ink3,
        };
        head = head.child(text(format!("checks {checks}")).font(sans(12.5, 400.0)).color(look));
    }
    let mut card = col()
        .key(format!("change-{index}"))
        .w_full()
        .mb(10.0)
        .padding(16.0)
        .gap(6.0)
        .fill(p.wash)
        .radius(12.0)
        .child(head)
        .child(text(model::change_summary(change)).font(sans(12.5, 400.0)).color(p.ink3).wrap());
    if !change.pr_error.is_empty() {
        card = card.child(text(format!("gh: {}", change.pr_error)).font(sans(12.0, 400.0)).color(p.bad).wrap());
    }
    for file in &change.files {
        card = card.child(
            row()
                .w_full()
                .gap(10.0)
                .child(text(file.path.clone()).font(mono(12.5)).color(p.ink2).truncate().grow(1.0).min_w(0.0))
                .child(text(format!("+{}", file.added)).font(mono(12.5)).color(p.ok))
                .child(text(format!("-{}", file.deleted)).font(mono(12.5)).color(p.bad)),
        );
    }
    card
}

fn leads_pane(s: &State, p: &Palette) -> El {
    let mut list = col().w_full().pb(24.0);
    let groups = model::leads_by_chief(&s.model);
    if groups.is_empty() {
        list = list.child(text("No leads").font(sans(13.0, 400.0)).color(p.ink4).px(20.0).pt(12.0));
    }
    for group in &groups {
        let mut header =
            row().items_center().gap(8.0).px(20.0).pt(20.0).pb(6.0).child(text(group.chief.name()).font(serif(16.0, 600.0)).color(p.ink));
        let topic = group.chief.topic();
        if !topic.is_empty() && topic != group.chief.name() {
            header = header.child(text(topic).font(sans(12.5, 400.0)).color(p.ink4));
        }
        if group.chief.endpoint_id.is_none() {
            header = header.child(text("no host lists this chief").font(sans(12.0, 400.0)).color(p.bad));
        }
        list = list.child(header.key(format!("chief-{}", group.chief.session_id)));
        for lead in &group.leads {
            list = list.child(lead_row(s, lead, p));
        }
    }
    col()
        .key("leads")
        .w(theme::LEADS_WIDTH)
        .h_full()
        .child(text("Leads").font(sans(13.0, 600.0)).color(p.ink3).px(20.0).pt(20.0))
        .child(col().key("leads-scroll").w_full().grow(1.0).scroll(ScrollSpec::default()).child(list))
}

fn lead_row(s: &State, lead: &LeadRow, p: &Palette) -> El {
    let target = Target::Lead(lead.session_id.clone());
    let selected = s.selected.as_ref() == Some(&target);
    let (_, tint) = state_look(&lead.state, p);
    let mut head = row()
        .w_full()
        .items_center()
        .gap(8.0)
        .child(text(lead.handle.clone()).font(sans(13.5, 600.0)).color(p.ink))
        .child(text(state_word(&lead.state).to_lowercase()).font(sans(12.5, 500.0)).color(tint));
    if !lead.activity.is_empty() {
        head = head.child(text(lead.activity.clone()).font(mono(11.5)).color(p.ink3));
    }
    head = head.child(el().grow(1.0));
    if lead.unseen {
        head = head.child(icon(&theme::DOT, 12.0).color(p.accent));
    }
    head = head.child(text(model::age(s.now, lead.since)).font(sans(12.5, 400.0)).color(p.ink4));
    let mut out = col()
        .key(format!("leadrow-{}", lead.session_id))
        .mx(8.0)
        .px(12.0)
        .py(8.0)
        .gap(3.0)
        .radius(12.0)
        .child(head)
        .child(text(lead.label.clone()).font(serif(14.5, 400.0)).color(p.ink2).truncate());
    for change in &lead.changes {
        out = out.child(text(change.clone()).font(sans(12.0, 400.0)).color(p.ink3).truncate());
    }
    if selected {
        out = out.fill(p.page);
    }
    out.on_press(move |s: &mut State| s.selected = Some(target.clone()))
}
