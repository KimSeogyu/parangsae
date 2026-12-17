//! Internal RFC 2104 HMAC-SHA256 signing and API-key validation helpers.
//!
//! Pure byte-slice operations with zero network, filesystem, clock, or
//! environment access.

use sha2::{Digest, Sha256};

pub(crate) const API_KEY_HEADER_NAME: &str = "X-MBX-APIKEY";

pub(crate) fn credentials_valid(api_key: &str, secret: &[u8]) -> bool {
    !api_key.is_empty() && api_key.bytes().all(|byte| byte.is_ascii_graphic()) && !secret.is_empty()
}

/// Pure RFC 2104 HMAC-SHA256 over `sha2::Sha256`.
pub fn hmac_sha256(key: &[u8], message: &[u8]) -> [u8; 32] {
    let mut block = [0u8; 64];
    if key.len() > block.len() {
        block[..32].copy_from_slice(&Sha256::digest(key));
    } else {
        block[..key.len()].copy_from_slice(key);
    }
    let mut inner_pad = [0x36u8; 64];
    let mut outer_pad = [0x5cu8; 64];
    for ((inner, outer), byte) in inner_pad.iter_mut().zip(&mut outer_pad).zip(block) {
        *inner ^= byte;
        *outer ^= byte;
    }
    let inner = Sha256::new()
        .chain_update(inner_pad)
        .chain_update(message)
        .finalize();
    Sha256::new()
        .chain_update(outer_pad)
        .chain_update(inner)
        .finalize()
        .into()
}

/// Lowercase hexadecimal RFC 2104 HMAC-SHA256 digest.
pub fn hmac_sha256_hex(key: &[u8], message: &[u8]) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mac = hmac_sha256(key, message);
    let mut out = String::with_capacity(64);
    for byte in mac {
        out.push(char::from(HEX[usize::from(byte >> 4)]));
        out.push(char::from(HEX[usize::from(byte & 0x0f)]));
    }
    out
}
