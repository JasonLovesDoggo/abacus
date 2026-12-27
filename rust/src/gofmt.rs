//! Go's text formats, for output that clients and log parsers already read.

use std::time::Duration;

/// `time.Duration.String()`: "1h2m3.5s", "1.5ms", "0s".
pub fn duration(d: Duration) -> String {
    let ns = d.as_nanos();
    if ns == 0 {
        return "0s".into();
    }

    let fraction = |n: u128, unit: u128| {
        let (whole, rest) = (n / unit, n % unit);
        if rest == 0 {
            return whole.to_string();
        }

        let digits = unit.ilog10() as usize;

        format!("{whole}.{}", format!("{rest:0digits$}").trim_end_matches('0'))
    };

    if ns < 1_000 {
        return format!("{ns}ns");
    }

    if ns < 1_000_000 {
        return format!("{}µs", fraction(ns, 1_000));
    }

    if ns < 1_000_000_000 {
        return format!("{}ms", fraction(ns, 1_000_000));
    }

    let minutes = ns / 60_000_000_000;
    let seconds = fraction(ns % 60_000_000_000, 1_000_000_000);
    match (minutes / 60, minutes % 60) {
        (0, 0) => format!("{seconds}s"),
        (0, m) => format!("{m}m{seconds}s"),
        (h, m) => format!("{h}h{m}m{seconds}s"),
    }
}

/// `strconv.Atoi`: the value, or `None` when it isn't a number that fits.
pub fn atoi(s: &str) -> Option<i64> {
    s.parse().ok()
}

/// Appends `s` as a JSON string, escaping <, > and & like encoding/json.
pub fn json_string(out: &mut Vec<u8>, s: &str) {
    out.push(b'"');

    for c in s.chars() {
        match c {
            '"' => out.extend_from_slice(b"\\\""),
            '\\' => out.extend_from_slice(b"\\\\"),
            '\n' => out.extend_from_slice(b"\\n"),
            '\r' => out.extend_from_slice(b"\\r"),
            '\t' => out.extend_from_slice(b"\\t"),
            '<' | '>' | '&' | '\u{2028}' | '\u{2029}' | '\0'..='\u{1f}' => {
                out.extend_from_slice(format!("\\u{:04x}", c as u32).as_bytes());
            }
            c => out.extend_from_slice(c.encode_utf8(&mut [0; 4]).as_bytes()),
        }
    }

    out.push(b'"');
}

/// `template.JSEscapeString`, which gin applies to JSONP callbacks.
pub fn js_escape(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for c in s.chars() {
        match c {
            '\\' => out.push_str("\\\\"),
            '\'' => out.push_str("\\'"),
            '"' => out.push_str("\\\""),
            '<' | '>' | '&' | '=' | '\0'..='\u{1f}' => out.push_str(&format!("\\u{:04X}", c as u32)),
            c if c.is_control() || c == '\u{2028}' || c == '\u{2029}' => {
                out.push_str(&format!("\\u{:04X}", c as u32));
            }
            c => out.push(c),
        }
    }

    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn durations_match_go() {
        for (ns, want) in [
            (0, "0s"),
            (999, "999ns"),
            (1_500, "1.5µs"),
            (2_070_000, "2.07ms"),
            (4_196_989_975, "4.196989975s"),
            (60_000_000_000, "1m0s"),
            (14_515_200_000_000_000, "4032h0m0s"),
        ] {
            assert_eq!(duration(Duration::from_nanos(ns)), want);
        }
    }

    #[test]
    fn strings_are_escaped() {
        let mut out = Vec::new();
        json_string(&mut out, "a<b>\"\\\n&");
        assert_eq!(out, br#""a\u003cb\u003e\"\\\n\u0026""#);

        assert_eq!(js_escape("a<b'\"=\n"), r#"a\u003Cb\'\"\u003D\u000A"#);
    }
}
