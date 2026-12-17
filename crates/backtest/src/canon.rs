//! RFC 8785 scalars this crate hashes, and lowercase sha256.
//!
//! Object keys are written in UTF-16 order by the caller. The strings here
//! are ASCII, so that order is byte order. No whitespace.

use std::collections::BTreeMap;
use std::fs::File;
use std::io;
use std::path::Path;

use sha2::{Digest, Sha256};

pub(crate) fn json_string(value: &str) -> String {
    let mut out = String::from("\"");
    for ch in value.chars() {
        match ch {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\u{0008}' => out.push_str("\\b"),
            '\u{000c}' => out.push_str("\\f"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c if c < '\u{20}' => {
                out.push_str(&format!("\\u{:04x}", u32::from(c)));
            }
            c => out.push(c),
        }
    }
    out.push('"');
    out
}

pub(crate) fn json_i64_map(map: &BTreeMap<String, i64>) -> String {
    let mut out = String::from("{");
    for (index, (key, value)) in map.iter().enumerate() {
        if index > 0 {
            out.push(',');
        }
        out.push_str(&json_string(key));
        out.push(':');
        out.push_str(&value.to_string());
    }
    out.push('}');
    out
}

pub(crate) fn sha256_bytes(bytes: &[u8]) -> [u8; 32] {
    let digest = Sha256::digest(bytes);
    let mut out = [0u8; 32];
    out.copy_from_slice(&digest);
    out
}

pub(crate) fn sha256_hex(bytes: &[u8]) -> String {
    hex_encode(&sha256_bytes(bytes))
}

pub(crate) fn sha256_file(path: &Path) -> io::Result<String> {
    let mut file = File::open(path)?;
    let mut hasher = Sha256::new();
    let mut buf = [0u8; 8192];
    loop {
        let n = io::Read::read(&mut file, &mut buf)?;
        if n == 0 {
            break;
        }
        hasher.update(&buf[..n]);
    }
    Ok(hex_encode(hasher.finalize().as_slice()))
}

pub(crate) fn hex_encode(bytes: &[u8]) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut out = String::with_capacity(bytes.len() * 2);
    for byte in bytes {
        out.push(char::from(HEX[usize::from(byte >> 4)]));
        out.push(char::from(HEX[usize::from(byte & 0x0f)]));
    }
    out
}

pub(crate) fn is_lower_hex64(text: &str) -> bool {
    text.len() == 64
        && text
            .bytes()
            .all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
}

pub(crate) fn parse_sha256_hex(hex: &str) -> Result<[u8; 32], String> {
    let bytes = hex.as_bytes();
    if bytes.len() != 64 {
        return Err(format!("sha256 must be 64 hex chars, got {}", bytes.len()));
    }
    let mut out = [0u8; 32];
    for (slot, pair) in out.iter_mut().zip(bytes.as_chunks::<2>().0) {
        let text = std::str::from_utf8(pair).map_err(|_| "sha256 is not UTF-8")?;
        *slot =
            u8::from_str_radix(text, 16).map_err(|_| format!("invalid hex in sha256: {hex}"))?;
    }
    Ok(out)
}

pub(crate) fn sync_parent(path: &Path) -> io::Result<()> {
    let parent = path
        .parent()
        .filter(|parent| !parent.as_os_str().is_empty())
        .unwrap_or_else(|| Path::new("."));
    File::open(parent)?.sync_all()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sha_hex_round_trip_and_validation() {
        let digest = sha256_bytes(b"alpha");
        let encoded = hex_encode(&digest);
        assert_eq!(encoded, sha256_hex(b"alpha"));
        assert!(is_lower_hex64(&encoded));
        assert!(!is_lower_hex64(&encoded.to_uppercase()));
        assert!(!is_lower_hex64("abcd"));
        assert_eq!(parse_sha256_hex(&encoded).unwrap(), digest);
        assert_eq!(parse_sha256_hex(&encoded.to_uppercase()).unwrap(), digest);
        assert!(parse_sha256_hex("short").is_err());
        assert!(parse_sha256_hex(&"z".repeat(64)).is_err());
    }

    #[test]
    fn json_i64_map_writes_sorted_jcs_object() {
        let map = BTreeMap::from([("b".to_owned(), -2), ("a\"1".to_owned(), 10)]);
        assert_eq!(json_i64_map(&map), "{\"a\\\"1\":10,\"b\":-2}");
        assert_eq!(json_i64_map(&BTreeMap::new()), "{}");
    }
}
