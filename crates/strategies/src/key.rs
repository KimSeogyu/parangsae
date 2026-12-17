//! Deterministic pure-integer SHA-256 `decision_key` derivation for idempotent replay.
//!
//! Zero external crates, zero floating-point arithmetic, and zero unsafe code.

use std::fmt;

use parangsae_core::{DecisionTime, Symbol, UtcMicros};

/// Domain separator bound into every `decision_key` digest.
pub const DECISION_KEY_DOMAIN: &[u8] = b"parangsae.strategies.decision_key.v1";

/// Current canonical strategy aggregation engine version.
pub const ENGINE_VERSION: u32 = 1;

/// Branded 32-byte deterministic idempotency key for a strategy decision.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct DecisionKey([u8; 32]);

impl DecisionKey {
    pub const fn from_bytes(bytes: [u8; 32]) -> Self {
        Self(bytes)
    }

    pub const fn as_bytes(&self) -> &[u8; 32] {
        &self.0
    }

    pub const fn into_bytes(self) -> [u8; 32] {
        self.0
    }

    pub fn to_hex(&self) -> String {
        const HEX: &[u8; 16] = b"0123456789abcdef";
        let mut out = String::with_capacity(64);
        for byte in self.0 {
            out.push(HEX[usize::from(byte >> 4)] as char);
            out.push(HEX[usize::from(byte & 0x0f)] as char);
        }
        out
    }
}

impl From<[u8; 32]> for DecisionKey {
    fn from(bytes: [u8; 32]) -> Self {
        Self(bytes)
    }
}

impl fmt::Display for DecisionKey {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.to_hex())
    }
}

/// Compute a deterministic SHA-256 `decision_key` over
/// `(engine_version, symbol, decision_ts, bar_close_time, config_id)`.
///
/// Uses domain-separated, length-prefixed big-endian framing so distinct tuples
/// cannot collide by concatenation ambiguity.
pub fn compute_decision_key(
    engine_version: u32,
    symbol: &str,
    decision_ts: DecisionTime,
    bar_close_time: UtcMicros,
    config_id: u64,
) -> [u8; 32] {
    let mut hasher = Sha256::new();
    let domain_len = DECISION_KEY_DOMAIN.len() as u32;
    hasher.update(&domain_len.to_be_bytes());
    hasher.update(DECISION_KEY_DOMAIN);
    hasher.update(&engine_version.to_be_bytes());
    let sym_bytes = symbol.as_bytes();
    let sym_len = sym_bytes.len() as u32;
    hasher.update(&sym_len.to_be_bytes());
    hasher.update(sym_bytes);
    hasher.update(&decision_ts.micros().micros().to_be_bytes());
    hasher.update(&bar_close_time.micros().to_be_bytes());
    hasher.update(&config_id.to_be_bytes());
    hasher.finalize()
}

/// Typed wrapper computing a [`DecisionKey`] for a validated [`Symbol`].
pub fn compute_symbol_decision_key(
    engine_version: u32,
    symbol: &Symbol,
    decision_ts: DecisionTime,
    bar_close_time: UtcMicros,
    config_id: u64,
) -> DecisionKey {
    DecisionKey(compute_decision_key(
        engine_version,
        symbol.as_str(),
        decision_ts,
        bar_close_time,
        config_id,
    ))
}

const K: [u32; 64] = [
    0x428a_2f98,
    0x7137_4491,
    0xb5c0_fbcf,
    0xe9b5_dba5,
    0x3956_c25b,
    0x59f1_11f1,
    0x923f_82a4,
    0xab1c_5ed5,
    0xd807_aa98,
    0x1283_5b01,
    0x2431_85be,
    0x550c_7dc3,
    0x72be_5d74,
    0x80de_b1fe,
    0x9bdc_06a7,
    0xc19b_f174,
    0xe49b_69c1,
    0xefbe_4786,
    0x0fc1_9dc6,
    0x240c_a1cc,
    0x2de9_2c6f,
    0x4a74_84aa,
    0x5cb0_a9dc,
    0x76f9_88da,
    0x983e_5152,
    0xa831_c66d,
    0xb003_27c8,
    0xbf59_7fc7,
    0xc6e0_0bf3,
    0xd5a7_9147,
    0x06ca_6351,
    0x1429_2967,
    0x27b7_0a85,
    0x2e1b_2138,
    0x4d2c_6dfc,
    0x5338_0d13,
    0x650a_7354,
    0x766a_0abb,
    0x81c2_c92e,
    0x9272_2c85,
    0xa2bf_e8a1,
    0xa81a_664b,
    0xc24b_8b70,
    0xc76c_51a3,
    0xd192_e819,
    0xd699_0624,
    0xf40e_3585,
    0x106a_a070,
    0x19a4_c116,
    0x1e37_6c08,
    0x2748_774c,
    0x34b0_bcb5,
    0x391c_0cb3,
    0x4ed8_aa4a,
    0x5b9c_ca4f,
    0x682e_6ff3,
    0x748f_82ee,
    0x78a5_636f,
    0x84c8_7814,
    0x8cc7_0208,
    0x90be_fffa,
    0xa450_6ceb,
    0xbef9_a3f7,
    0xc671_78f2,
];

const INITIAL_STATE: [u32; 8] = [
    0x6a09_e667,
    0xbb67_ae85,
    0x3c6e_f372,
    0xa54f_f53a,
    0x510e_527f,
    0x9b05_688c,
    0x1f83_d9ab,
    0x5be0_cd19,
];

struct Sha256 {
    state: [u32; 8],
    buf: [u8; 64],
    buf_len: usize,
    total_bytes: u64,
}

impl Sha256 {
    const fn new() -> Self {
        Self {
            state: INITIAL_STATE,
            buf: [0; 64],
            buf_len: 0,
            total_bytes: 0,
        }
    }

    fn update(&mut self, mut data: &[u8]) {
        self.total_bytes = self.total_bytes.wrapping_add(data.len() as u64);
        if self.buf_len > 0 {
            let take = (64 - self.buf_len).min(data.len());
            self.buf[self.buf_len..self.buf_len + take].copy_from_slice(&data[..take]);
            self.buf_len += take;
            data = &data[take..];
            if self.buf_len == 64 {
                let block = self.buf;
                self.compress(&block);
                self.buf_len = 0;
            }
        }
        while data.len() >= 64 {
            let mut block = [0u8; 64];
            block.copy_from_slice(&data[..64]);
            self.compress(&block);
            data = &data[64..];
        }
        if !data.is_empty() {
            self.buf[..data.len()].copy_from_slice(data);
            self.buf_len = data.len();
        }
    }

    fn finalize(mut self) -> [u8; 32] {
        let bit_len = self.total_bytes.wrapping_mul(8);
        self.buf[self.buf_len] = 0x80;
        self.buf_len += 1;
        if self.buf_len > 56 {
            for b in &mut self.buf[self.buf_len..64] {
                *b = 0;
            }
            let block = self.buf;
            self.compress(&block);
            self.buf_len = 0;
        }
        for b in &mut self.buf[self.buf_len..56] {
            *b = 0;
        }
        self.buf[56..64].copy_from_slice(&bit_len.to_be_bytes());
        let block = self.buf;
        self.compress(&block);

        let mut out = [0u8; 32];
        for (i, word) in self.state.iter().enumerate() {
            out[i * 4..i * 4 + 4].copy_from_slice(&word.to_be_bytes());
        }
        out
    }

    fn compress(&mut self, block: &[u8; 64]) {
        let mut w = [0u32; 64];
        for (i, slot) in w[..16].iter_mut().enumerate() {
            let o = i * 4;
            *slot = u32::from_be_bytes([block[o], block[o + 1], block[o + 2], block[o + 3]]);
        }
        for i in 16..64 {
            let s0 = w[i - 15].rotate_right(7) ^ w[i - 15].rotate_right(18) ^ (w[i - 15] >> 3);
            let s1 = w[i - 2].rotate_right(17) ^ w[i - 2].rotate_right(19) ^ (w[i - 2] >> 10);
            w[i] = w[i - 16]
                .wrapping_add(s0)
                .wrapping_add(w[i - 7])
                .wrapping_add(s1);
        }

        let [mut a, mut b, mut c, mut d, mut e, mut f, mut g, mut h] = self.state;
        for i in 0..64 {
            let s1 = e.rotate_right(6) ^ e.rotate_right(11) ^ e.rotate_right(25);
            let ch = (e & f) ^ ((!e) & g);
            let temp1 = h
                .wrapping_add(s1)
                .wrapping_add(ch)
                .wrapping_add(K[i])
                .wrapping_add(w[i]);
            let s0 = a.rotate_right(2) ^ a.rotate_right(13) ^ a.rotate_right(22);
            let maj = (a & b) ^ (a & c) ^ (b & c);
            let temp2 = s0.wrapping_add(maj);

            h = g;
            g = f;
            f = e;
            e = d.wrapping_add(temp1);
            d = c;
            c = b;
            b = a;
            a = temp1.wrapping_add(temp2);
        }

        self.state[0] = self.state[0].wrapping_add(a);
        self.state[1] = self.state[1].wrapping_add(b);
        self.state[2] = self.state[2].wrapping_add(c);
        self.state[3] = self.state[3].wrapping_add(d);
        self.state[4] = self.state[4].wrapping_add(e);
        self.state[5] = self.state[5].wrapping_add(f);
        self.state[6] = self.state[6].wrapping_add(g);
        self.state[7] = self.state[7].wrapping_add(h);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sha256_hex(msg: &[u8]) -> String {
        let mut h = Sha256::new();
        h.update(msg);
        DecisionKey(h.finalize()).to_hex()
    }

    #[test]
    fn sha256_matches_nist_fips_180_4_vectors() {
        assert_eq!(
            sha256_hex(b""),
            "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
        );
        assert_eq!(
            sha256_hex(b"abc"),
            "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
        );
        assert_eq!(
            sha256_hex(b"abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq"),
            "248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1"
        );
    }

    #[test]
    fn decision_key_is_deterministic_and_sensitive_to_every_tuple_field() {
        let sym_a = Symbol::new("NVDAUSDT").expect("sym_a");
        let sym_b = Symbol::new("XAUUSDT").expect("sym_b");
        let d_ts = DecisionTime::from_micros(UtcMicros::from_micros(1_780_000_000_000_000));
        let d_ts2 = DecisionTime::from_micros(UtcMicros::from_micros(1_780_000_000_000_001));
        let close_ts = UtcMicros::from_micros(1_779_999_999_000_000);
        let close_ts2 = UtcMicros::from_micros(1_779_999_999_000_001);

        let k1 = compute_symbol_decision_key(ENGINE_VERSION, &sym_a, d_ts, close_ts, 42);
        let k1_again = compute_symbol_decision_key(ENGINE_VERSION, &sym_a, d_ts, close_ts, 42);
        assert_eq!(k1, k1_again);

        assert_ne!(
            k1,
            compute_symbol_decision_key(ENGINE_VERSION + 1, &sym_a, d_ts, close_ts, 42)
        );
        assert_ne!(
            k1,
            compute_symbol_decision_key(ENGINE_VERSION, &sym_b, d_ts, close_ts, 42)
        );
        assert_ne!(
            k1,
            compute_symbol_decision_key(ENGINE_VERSION, &sym_a, d_ts2, close_ts, 42)
        );
        assert_ne!(
            k1,
            compute_symbol_decision_key(ENGINE_VERSION, &sym_a, d_ts, close_ts2, 42)
        );
        assert_ne!(
            k1,
            compute_symbol_decision_key(ENGINE_VERSION, &sym_a, d_ts, close_ts, 43)
        );
    }
}
