//! Compact references in plain text: `owner/repo#12` and `repo#12` link to the GitHub pull
//! request (GitHub redirects `/pull/N` to an issue), and a Linear issue key such as `ENG-123`
//! links to its issue. A bare repo or a team key links only when the links seen so far, or the
//! host's `options.links`, say where it points; otherwise it stays text. Bare `#12` and
//! Linear project keys (`P-ENG-12`, whose URLs carry a name slug, not the key) stay text.

use std::collections::{BTreeMap, BTreeSet};
use std::hash::{Hash, Hasher};
use std::ops::Range;

use rune_kit::TextLink;

use crate::api::Links;

const GITHUB: &str = "github.com/";
const LINEAR: &str = "linear.app/";
/// Words that sit before `#12` in prose without naming a repo.
const NOT_REPOS: [&str; 28] = [
    "pr", "prs", "pull", "issue", "issues", "mr", "build", "job", "run", "sprint", "phase", "step", "ticket", "bug", "task", "incident",
    "case", "no", "number", "item", "fig", "section", "line", "test", "release", "version", "c", "f",
];
/// Endings that make `name.md#3` a file and its anchor, not a repo.
const FILE_ENDINGS: [&str; 26] = [
    ".md", ".go", ".rs", ".ts", ".tsx", ".js", ".jsx", ".json", ".yaml", ".yml", ".html", ".txt", ".toml", ".py", ".sh", ".css", ".java",
    ".c", ".h", ".cpp", ".rb", ".sql", ".mod", ".lock", ".cfg", ".xml",
];
/// First path segments of GitHub pages that aren't an owner's.
const NOT_OWNERS: [&str; 14] = [
    "orgs",
    "repos",
    "settings",
    "users",
    "apps",
    "marketplace",
    "sponsors",
    "topics",
    "collections",
    "features",
    "enterprise",
    "login",
    "notifications",
    "search",
];
const MAX_TEAM_KEY: usize = 7;

/// Where compact references point, learned from links and configuration.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Refs {
    /// Each repo name, lower-cased, with the owners it was seen under: lower-cased, then as first
    /// written, since GitHub owners are case-insensitive.
    repos: BTreeMap<String, BTreeMap<String, String>>,
    /// The configured owners for a bare repo, in order.
    owners: Vec<String>,
    /// Each Linear team key with the workspace URLs its issues were seen in.
    teams: BTreeMap<String, BTreeSet<String>>,
    /// A pull request's state, by its URL, for its links' hover text.
    pr_states: BTreeMap<String, String>,
}

/// Leaves out `pr_states`: hover text is read at each draw, so a PR's checks flipping needn't
/// move `Linking::version` and relink every cached block.
impl Hash for Refs {
    fn hash<H: Hasher>(&self, state: &mut H) {
        (&self.repos, &self.owners, &self.teams).hash(state);
    }
}

impl Refs {
    /// Takes in one host's `options.links`. The first host to list owners decides their order.
    pub fn configure(&mut self, links: &Links) {
        for owner in &links.github_owners {
            let owner = owner.trim();
            if !owner.is_empty() && !self.owners.iter().any(|known| known.eq_ignore_ascii_case(owner)) {
                self.owners.push(owner.to_string());
            }
        }
        let workspace = links.linear_workspace.trim().trim_end_matches('/');
        if workspace.is_empty() {
            return;
        }
        for team in &links.linear_teams {
            let team = team.trim();
            if is_team_key(team) {
                self.teams.entry(team.to_string()).or_default().insert(workspace.to_ascii_lowercase());
            }
        }
    }

    /// Learns repos and Linear workspaces from the GitHub and Linear links in `text`.
    pub fn learn(&mut self, text: &str) {
        for (at, _) in text.match_indices(GITHUB) {
            if !starts_link(text, at) {
                continue;
            }
            let mut parts = text[at + GITHUB.len()..].split('/');
            let (Some(owner), Some(repo)) = (parts.next(), parts.next()) else { continue };
            let repo = repo.split(|c: char| !repo_char(c)).next().unwrap_or_default().trim_end_matches('.');
            let repo = repo.strip_suffix(".git").unwrap_or(repo);
            let page = NOT_OWNERS.contains(&owner.to_ascii_lowercase().as_str());
            if is_owner(owner) && !page && is_repo(repo) {
                let owners = self.repos.entry(repo.to_ascii_lowercase()).or_default();
                owners.entry(owner.to_ascii_lowercase()).or_insert_with(|| owner.to_string());
            }
        }
        for (at, _) in text.match_indices(LINEAR) {
            if !starts_link(text, at) {
                continue;
            }
            let rest = &text[at + LINEAR.len()..];
            let Some((workspace, rest)) = rest.split_once('/') else { continue };
            let Some(key) = rest.strip_prefix("issue/") else { continue };
            let key = key.split(|c: char| !(c.is_ascii_alphanumeric() || c == '-')).next().unwrap_or_default();
            let Some((team, number)) = key.split_once('-') else { continue };
            let number = number.split('-').next().unwrap_or_default();
            let slug_ok = !workspace.is_empty() && workspace.chars().all(|c| c.is_ascii_alphanumeric() || c == '-');
            if slug_ok && is_team_key(team) && !number.is_empty() && number.chars().all(|c| c.is_ascii_digit()) {
                let base = format!("https://linear.app/{}", workspace.to_ascii_lowercase());
                self.teams.entry(team.to_string()).or_default().insert(base);
            }
        }
    }

    /// Learns a lead's pull request: its repo, and its state for hover text. The first state
    /// learned for a URL stays, so an open lead's beats a closed lead's older copy.
    pub fn learn_pr(&mut self, url: &str, state: String) {
        self.learn(url);
        if !state.is_empty() {
            self.pr_states.entry(url.trim_end_matches('/').to_ascii_lowercase()).or_insert(state);
        }
    }

    /// What a link's hover shows after its URL: a known pull request's state.
    pub fn state_of(&self, url: &str) -> Option<&str> {
        self.pr_states.get(&url.trim_end_matches('/').to_ascii_lowercase()).map(String::as_str)
    }

    fn owner_of(&self, repo: &str) -> Option<&str> {
        match self.repos.get(&repo.to_ascii_lowercase()) {
            Some(owners) if owners.len() == 1 => owners.values().next().map(String::as_str),
            Some(owners) => self.owners.iter().find(|owner| owners.contains_key(&owner.to_ascii_lowercase())).map(String::as_str),
            None => self.owners.first().map(String::as_str),
        }
    }

    fn workspace_of(&self, team: &str) -> Option<&str> {
        match self.teams.get(team) {
            Some(bases) if bases.len() == 1 => bases.first().map(String::as_str),
            _ => None,
        }
    }

    /// The compact references in a plain run of text that resolve to a URL.
    pub fn find(&self, run: &str) -> Vec<TextLink> {
        self.find_refs(run).into_iter().map(|(range, url)| TextLink::new(range, url)).collect()
    }

    fn find_refs(&self, run: &str) -> Vec<(Range<usize>, String)> {
        let mut out = self.github_refs(run);
        out.extend(self.linear_keys(run));
        out
    }

    fn github_refs(&self, run: &str) -> Vec<(Range<usize>, String)> {
        let mut out = Vec::new();
        for (hash, _) in run.match_indices('#') {
            let digits = run[hash + 1..].find(|c: char| !c.is_ascii_digit()).map_or(run.len(), |i| hash + 1 + i);
            if digits == hash + 1 || run[digits..].chars().next().is_some_and(word_char) {
                continue;
            }
            let repo = run[start_of(run, hash, repo_char)..hash].trim_start_matches('.');
            let repo_start = hash - repo.len();
            if !is_repo(repo) {
                continue;
            }
            let number = &run[hash + 1..digits];
            let (start, url) = if run[..repo_start].ends_with('/') {
                let slash = repo_start - 1;
                let owner_start = start_of(run, slash, owner_char);
                let owner = &run[owner_start..slash];
                if !is_owner(owner) || before_breaks(run, owner_start) {
                    continue;
                }
                (owner_start, format!("https://github.com/{owner}/{repo}/pull/{number}"))
            } else {
                if before_breaks(run, repo_start) || NOT_REPOS.contains(&repo.to_ascii_lowercase().as_str()) {
                    continue;
                }
                let Some(owner) = self.owner_of(repo) else { continue };
                (repo_start, format!("https://github.com/{owner}/{repo}/pull/{number}"))
            };
            out.push((start..digits, url));
        }
        out
    }

    fn linear_keys(&self, run: &str) -> Vec<(Range<usize>, String)> {
        let mut out = Vec::new();
        for (dash, _) in run.match_indices('-') {
            let team_start = start_of(run, dash, |c| c.is_ascii_alphanumeric());
            let team = &run[team_start..dash];
            let digits = run[dash + 1..].find(|c: char| !c.is_ascii_digit()).map_or(run.len(), |i| dash + 1 + i);
            if !is_team_key(team) || digits == dash + 1 {
                continue;
            }
            let before = run[..team_start].chars().next_back();
            if before.is_some_and(|c| word_char(c) || matches!(c, '-' | '/' | '.' | '#' | '@')) {
                continue;
            }
            let after = run[digits..].chars().next();
            if after.is_some_and(|c| word_char(c) || c == '-') {
                continue;
            }
            let Some(workspace) = self.workspace_of(team) else { continue };
            out.push((team_start..digits, format!("{workspace}/issue/{}", &run[team_start..digits])));
        }
        out
    }
}

/// Where the run of `keep` chars that ends at byte `end` begins.
fn start_of(run: &str, end: usize, keep: impl Fn(char) -> bool) -> usize {
    run[..end].char_indices().rev().find(|&(_, c)| !keep(c)).map_or(0, |(at, c)| at + c.len_utf8())
}

/// A host name starts at `at` as a URL's, not inside a longer one (`api.github.com`).
fn starts_link(text: &str, at: usize) -> bool {
    let before = &text[..at];
    before.ends_with("://") || before.ends_with("://www.")
}

/// A repo name: starts with a letter or digit, holds a letter, and isn't a file name.
fn is_repo(repo: &str) -> bool {
    let lower = repo.to_ascii_lowercase();
    let version = lower.strip_prefix('v').is_some_and(|rest| rest.chars().all(|c| c.is_ascii_digit() || c == '.'));
    !version
        && repo.starts_with(|c: char| c.is_ascii_alphanumeric())
        && repo.chars().any(|c| c.is_ascii_alphabetic())
        && !FILE_ENDINGS.iter().any(|ending| lower.ends_with(ending))
}

fn word_char(c: char) -> bool {
    c.is_alphanumeric() || c == '_'
}

fn repo_char(c: char) -> bool {
    c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.')
}

fn owner_char(c: char) -> bool {
    c.is_ascii_alphanumeric() || c == '-'
}

fn is_owner(owner: &str) -> bool {
    !owner.is_empty() && owner.len() <= 39 && owner.chars().all(owner_char) && !owner.starts_with('-')
}

fn is_team_key(team: &str) -> bool {
    team.len() <= MAX_TEAM_KEY
        && team.starts_with(|c: char| c.is_ascii_uppercase())
        && team.chars().all(|c| c.is_ascii_uppercase() || c.is_ascii_digit())
}

/// A reference glued to what comes before it (a path, a URL, a longer word) isn't one.
fn before_breaks(run: &str, start: usize) -> bool {
    run[..start].chars().next_back().is_some_and(|c| word_char(c) || matches!(c, '/' | '.' | '-' | '@' | ':' | '#'))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn refs() -> Refs {
        let mut refs = Refs::default();
        refs.learn("see https://github.com/acme/studio.site/pull/300 and https://github.com/Tally/anvil/pull/9");
        refs.learn("https://linear.app/acme/issue/ENG-14654/some-slug and https://linear.app/acme/issue/DO-2");
        refs
    }

    fn found(refs: &Refs, run: &str) -> Vec<(String, String)> {
        let mut out: Vec<_> = refs.find_refs(run).into_iter().map(|(range, url)| (run[range].to_string(), url)).collect();
        out.sort_by_key(|(text, _)| run.find(text.as_str()));
        out
    }

    fn pair(text: &str, url: &str) -> (String, String) {
        (text.to_string(), url.to_string())
    }

    #[test]
    fn a_bare_repo_seen_under_one_owner_links_to_its_pull_request() {
        assert_eq!(
            found(&refs(), "Merged studio.site#306, then anvil#274."),
            [
                pair("studio.site#306", "https://github.com/acme/studio.site/pull/306"),
                pair("anvil#274", "https://github.com/Tally/anvil/pull/274")
            ]
        );
    }

    #[test]
    fn an_owner_and_repo_link_without_having_been_seen() {
        assert_eq!(found(&Refs::default(), "(tally/ferry#12)"), [pair("tally/ferry#12", "https://github.com/tally/ferry/pull/12")]);
    }

    #[test]
    fn a_repo_never_seen_takes_the_first_configured_owner_and_stays_text_without_one() {
        assert!(found(&Refs::default(), "ferry#12").is_empty(), "no owner known: no guess");
        let mut refs = Refs::default();
        refs.configure(&Links { github_owners: vec!["tidepool".into(), "acme".into()], ..Links::default() });
        assert_eq!(found(&refs, "ferry#12"), [pair("ferry#12", "https://github.com/tidepool/ferry/pull/12")]);
    }

    #[test]
    fn a_repo_seen_under_two_owners_links_only_when_the_configuration_picks_one() {
        let mut refs = refs();
        refs.learn("https://github.com/other/anvil/pull/1");
        assert!(found(&refs, "anvil#5").is_empty(), "ambiguous: no guess");
        refs.configure(&Links { github_owners: vec!["acme".into(), "other".into()], ..Links::default() });
        assert_eq!(found(&refs, "anvil#5"), [pair("anvil#5", "https://github.com/other/anvil/pull/5")], "acme has no anvil");
    }

    #[test]
    fn bare_numbers_prose_words_files_versions_and_glued_text_stay_text() {
        let mut refs = refs();
        refs.configure(&Links { github_owners: vec!["acme".into()], ..Links::default() });
        let runs = [
            "#12",
            "PR#12",
            "issue#4",
            "Phase#2",
            "C#12",
            "Build#1234",
            "12#34",
            "1.2#3",
            "v1.2.3#4",
            "README.md#3",
            "main.py#3",
            "docs/guide.md#3",
            "anvil#12a",
            "x/anvil#",
            "https://x.io/anvil#12",
            "@anvil#3",
        ];
        for run in runs {
            assert!(found(&refs, run).is_empty(), "{run}: {:?}", found(&refs, run));
        }
    }

    #[test]
    fn text_with_multibyte_characters_scans_without_panicking() {
        let refs = refs();
        for run in ["naïve-approach", "café-style", "this—well-known", "“quoted-word”", "—anvil#12", "日本語#1", "ünï/repo#3"]
        {
            found(&refs, run);
        }
        assert_eq!(found(&refs, "“ENG-12”"), [pair("ENG-12", "https://linear.app/acme/issue/ENG-12")]);
        assert_eq!(found(&refs, "“studio.site#306”"), [pair("studio.site#306", "https://github.com/acme/studio.site/pull/306")]);
    }

    #[test]
    fn learning_takes_whole_github_urls_only_and_owners_ignore_case() {
        let mut refs = Refs::default();
        refs.learn("Pushed to https://github.com/acme/ferry.");
        refs.learn("Clone https://github.com/acme/tidepool.git");
        refs.learn("https://api.github.com/repos/acme/tally/pulls/3 and https://github.com/orgs/acme/projects/1");
        refs.learn("https://github.com/Acme/ferry/pull/1 and https://github.com/acme/ferry/pull/2");
        assert_eq!(found(&refs, "ferry#3"), [pair("ferry#3", "https://github.com/acme/ferry/pull/3")], "one owner, either case");
        assert_eq!(found(&refs, "tidepool#3"), [pair("tidepool#3", "https://github.com/acme/tidepool/pull/3")]);
        assert!(found(&refs, "acme#5").is_empty(), "API and org pages teach nothing");
        assert!(found(&refs, "tally#5").is_empty());
    }

    #[test]
    fn a_pull_requests_state_moves_no_hash() {
        use std::collections::hash_map::DefaultHasher;
        let hash = |refs: &Refs| {
            let mut hasher = DefaultHasher::new();
            refs.hash(&mut hasher);
            hasher.finish()
        };
        let mut open = Refs::default();
        open.learn_pr("https://github.com/acme/ferry/pull/3", "Open".into());
        let mut merged = Refs::default();
        merged.learn_pr("https://github.com/acme/ferry/pull/3", "Merged".into());
        assert_eq!(hash(&open), hash(&merged));
        merged.learn("https://github.com/acme/tally/pull/1");
        assert_ne!(hash(&open), hash(&merged), "a new repo relinks");
    }

    #[test]
    fn a_linear_key_links_when_its_team_was_seen() {
        assert_eq!(
            found(&refs(), "Filed ENG-14654 and DO-7."),
            [pair("ENG-14654", "https://linear.app/acme/issue/ENG-14654"), pair("DO-7", "https://linear.app/acme/issue/DO-7")]
        );
    }

    #[test]
    fn keys_of_unknown_teams_project_keys_and_glued_keys_stay_text() {
        let refs = refs();
        for run in ["UTF-8", "SHA-256", "P-ENG-1298", "ENG-12-3", "eng-12", "ENG-12x", "/ENG-12", "ENGINEERS-1"] {
            assert!(found(&refs, run).is_empty(), "{run}");
        }
    }

    #[test]
    fn configured_teams_link_into_the_configured_workspace() {
        let mut refs = Refs::default();
        assert!(found(&refs, "QA-3").is_empty());
        refs.configure(&Links {
            linear_workspace: "https://linear.app/tally/".into(),
            linear_teams: vec!["QA".into()],
            ..Links::default()
        });
        assert_eq!(found(&refs, "QA-3"), [pair("QA-3", "https://linear.app/tally/issue/QA-3")]);
        refs.learn("https://linear.app/Tally/issue/QA-1");
        assert_eq!(found(&refs, "QA-3"), [pair("QA-3", "https://linear.app/tally/issue/QA-3")], "one workspace, either case");
    }

    #[test]
    fn a_team_seen_in_two_workspaces_stays_text() {
        let mut refs = refs();
        refs.learn("https://linear.app/other/issue/ENG-1");
        assert!(found(&refs, "ENG-5").is_empty());
    }

    #[test]
    fn a_pull_requests_state_is_kept_for_its_hover() {
        let mut refs = Refs::default();
        refs.learn_pr("https://github.com/acme/ferry/pull/3", "merged".into());
        refs.learn_pr("https://github.com/acme/ferry/pull/3", "open".into());
        assert_eq!(refs.state_of("https://github.com/acme/ferry/pull/3/"), Some("merged"));
        assert_eq!(found(&refs, "ferry#3"), [pair("ferry#3", "https://github.com/acme/ferry/pull/3")]);
    }
}
