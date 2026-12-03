//! The version the binary reports: version.txt's release, the project's only version source,
//! plus the commit the build came from, MAJOR.MINOR.PATCH[-(alpha|beta|rc).N]+<oid>, with .dirty
//! when the code had uncommitted changes. Outside a checkout, as in an image build,
//! PROJECT_GIT_OID names the commit instead.

use std::path::PathBuf;
use std::process::Command;

/// The binary's code: an uncommitted change there marks a build dirty.
const CODE: &[&str] = &["crates", "Cargo.toml", "Cargo.lock", "version.txt"];

fn main() {
    let dir = std::env::var_os("CARGO_MANIFEST_DIR").expect("cargo names the package's folder");
    let root = PathBuf::from(dir).join("../..");
    let path = root.join("version.txt");
    let text = std::fs::read_to_string(&path).unwrap_or_else(|e| panic!("reading {}: {e}", path.display()));
    let Some(release) = release(&text) else {
        panic!("{} must contain exactly one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] version, not {text:?}", path.display());
    };
    // No optional locks: the build must not take the index lock from git commands beside it.
    let git = |args: &[&str]| -> Option<String> {
        let out = Command::new("git").arg("--no-optional-locks").args(args).current_dir(&root).output().ok()?;
        out.status.success().then(|| String::from_utf8_lossy(&out.stdout).trim().to_string())
    };
    // Again when the code or version.txt changes or a commit moves HEAD. Only paths that exist:
    // cargo runs a script on every build while a path it watches is missing.
    let mut watched: Vec<PathBuf> = CODE.iter().map(|path| root.join(path)).collect();
    let refs = ["HEAD".to_string()].into_iter().chain(git(&["symbolic-ref", "-q", "HEAD"])).chain(["packed-refs".to_string()]);
    watched.extend(refs.filter_map(|name| git(&["rev-parse", "--git-path", &name])).map(|path| root.join(path)));
    for path in watched.iter().filter(|path| path.exists()) {
        println!("cargo::rerun-if-changed={}", path.display());
    }
    println!("cargo::rerun-if-env-changed=PROJECT_GIT_OID");
    let head = git(&["rev-parse", "--verify", "--short", "HEAD"]).filter(|oid| !oid.is_empty());
    let oid = match head {
        Some(oid) => {
            let mut status = vec!["status", "--porcelain", "--"];
            status.extend(CODE);
            let dirty = git(&status).is_some_and(|changes| !changes.is_empty());
            format!("{oid}{}", if dirty { ".dirty" } else { "" })
        }
        None => std::env::var("PROJECT_GIT_OID").unwrap_or_default().trim().to_string(),
    };
    // SemVer build metadata: dot-separated identifiers of letters, digits and hyphens.
    if oid.is_empty() || !oid.split('.').all(|id| !id.is_empty() && id.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-')) {
        panic!("a Git checkout or PROJECT_GIT_OID must name the commit, not {oid:?}");
    }
    println!("cargo::rustc-env=PROJECT_VERSION={release}+{oid}");
}

/// The release in version.txt's one line: v, then MAJOR.MINOR.PATCH and an optional
/// -(alpha|beta|rc).N prerelease, each number without leading zeros.
fn release(text: &str) -> Option<&str> {
    let release = text.strip_suffix('\n').unwrap_or(text).strip_prefix('v')?;
    let number = |part: &str| !part.is_empty() && part.bytes().all(|b| b.is_ascii_digit()) && (part == "0" || !part.starts_with('0'));
    let (core, pre) = match release.split_once('-') {
        Some((core, pre)) => (core, Some(pre)),
        None => (release, None),
    };
    let parts: Vec<&str> = core.split('.').collect();
    if parts.len() != 3 || !parts.into_iter().all(number) {
        return None;
    }
    if let Some(pre) = pre {
        let (kind, num) = pre.split_once('.')?;
        if !matches!(kind, "alpha" | "beta" | "rc") || !number(num) {
            return None;
        }
    }
    Some(release)
}
