//! Path matching, with the same corner cases as gin's router.

use std::borrow::Cow;

use crate::metrics::Route;

#[derive(Debug, PartialEq)]
pub enum Match<'a> {
    Route(Route, &'a str, &'a str),
    /// Gin redirects when adding or removing a trailing slash would match.
    Redirect(String),
    None,
}

pub fn find<'a>(method: &str, path: &'a str) -> Match<'a> {
    let fixed: &[(&str, Route)] = match method {
        "GET" => &[
            ("/healthcheck", Route::Healthcheck),
            ("/docs", Route::Docs),
            ("/stats", Route::Stats),
            ("/favicon.svg", Route::FaviconSvg),
            ("/favicon.ico", Route::FaviconIco),
        ],
        "HEAD" => &[("/favicon.svg", Route::FaviconSvg), ("/favicon.ico", Route::FaviconIco)],
        "POST" => &[],
        _ => return Match::None,
    };

    for (route, name) in fixed {
        if path == *route {
            return Match::Route(*name, "", "");
        }

        if path.strip_suffix('/') == Some(route) {
            return Match::Redirect(route.to_string());
        }
    }

    if method == "HEAD" {
        return Match::None;
    }

    let Some((action, rest)) = path.strip_prefix('/').and_then(|p| p.split_once('/')) else {
        return if path == "/create" { Match::Redirect("/create/".into()) } else { Match::None };
    };

    match (method, action) {
        ("GET", "get") => counter(path, rest, Route::Get, Route::GetShield),
        ("GET", "hit") => counter(path, rest, Route::Hit, Route::HitShield),
        (_, "create") if rest.is_empty() => Match::Route(Route::CreateRandom, "", ""),
        (_, "create") => catch_all(path, rest, Route::Create),
        ("GET", "stream") => catch_all(path, rest, Route::Stream),
        ("GET", "info") => catch_all(path, rest, Route::Info),
        ("POST", "delete") => catch_all(path, rest, Route::Delete),
        ("POST", "set") => catch_all(path, rest, Route::Set),
        ("POST", "reset") => catch_all(path, rest, Route::Reset),
        ("POST", "update") => catch_all(path, rest, Route::Update),
        _ => Match::None,
    }
}

/// `/:namespace/:key` and `/:namespace/:key/shield`.
fn counter<'a>(path: &'a str, rest: &'a str, plain: Route, shield: Route) -> Match<'a> {
    let Some((namespace, rest)) = rest.split_once('/') else {
        return Match::None;
    };

    if rest.is_empty() {
        return Match::Redirect(path[..path.len() - 1].to_string());
    }

    match rest.split_once('/') {
        None => Match::Route(plain, namespace, rest),
        Some((key, "shield")) => Match::Route(shield, namespace, key),
        Some((_, "" | "shield/")) => Match::Redirect(path[..path.len() - 1].to_string()),
        _ => Match::None,
    }
}

/// `/:namespace/*key`, where the key keeps any further slashes.
fn catch_all<'a>(path: &str, rest: &'a str, route: Route) -> Match<'a> {
    match rest.split_once('/') {
        Some((namespace, key)) => Match::Route(route, namespace, key),
        None if rest.is_empty() => Match::None,
        None => Match::Redirect(format!("{path}/")),
    }
}

/// Decodes %XX, or returns `None` if one is malformed.
pub fn percent_decode(s: &str, plus_is_space: bool) -> Option<Cow<'_, str>> {
    if !s.bytes().any(|b| b == b'%' || (plus_is_space && b == b'+')) {
        return Some(Cow::Borrowed(s));
    }

    let mut out = Vec::with_capacity(s.len());
    let mut bytes = s.bytes();
    while let Some(b) = bytes.next() {
        out.push(match b {
            b'%' => {
                let hex = |b: Option<u8>| (b? as char).to_digit(16);
                (hex(bytes.next())? * 16 + hex(bytes.next())?) as u8
            }
            b'+' if plus_is_space => b' ',
            b => b,
        });
    }

    Some(Cow::Owned(match String::from_utf8(out) {
        Ok(s) => s,
        Err(e) => String::from_utf8_lossy(e.as_bytes()).into_owned(),
    }))
}

/// The first value of a query parameter. Like Go, skips malformed pairs and
/// any containing a semicolon.
pub fn query<'a>(raw: &'a str, name: &str) -> Option<Cow<'a, str>> {
    raw.split('&').filter(|pair| !pair.is_empty() && !pair.contains(';')).find_map(|pair| {
        let (key, value) = pair.split_once('=').unwrap_or((pair, ""));
        let key = percent_decode(key, true)?;
        let value = percent_decode(value, true)?;

        (key == name).then_some(value)
    })
}

/// Encodes a decoded path for a Location header, like Go's `URL.EscapedPath`.
pub fn encode_path(path: &str) -> String {
    let mut out = String::with_capacity(path.len());
    for b in path.bytes() {
        if b.is_ascii_alphanumeric() || b"-_.~$&+,/:;=@".contains(&b) {
            out.push(b as char);
        } else {
            out.push_str(&format!("%{b:02X}"));
        }
    }

    out
}
