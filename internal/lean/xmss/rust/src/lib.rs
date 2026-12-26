//! leanVM's XMSS signatures and the proofs that aggregate them, for Go to call.
//!
//! Everything passes as bytes, but for a secret key, which stays here behind a pointer.
//! `internal/lean/xmss/xmss.go` is the only caller, and documents the functions.

use std::panic::catch_unwind;
use std::slice;
use std::sync::OnceLock;
use std::sync::mpsc::{Sender, channel, sync_channel};

use leanvm::xmss::{
    Decode, Encode, Epoch, MESSAGE_LEN, Message, PUB_KEY_SSZ_LEN, SIGNATURE_SSZ_LEN, XmssPublicKey, XmssSecretKey,
    XmssSignature, key_gen_from_seed, sign, verify,
};
use leanvm::{ClaimSelection, EthereumProof, SignatureClaims, XmssClaimGroup, aggregate};

// The sizes of Pubkey and Signature in internal/lean/types.
const _: () = assert!(PUB_KEY_SSZ_LEN == 32 && SIGNATURE_SSZ_LEN == 1208 && MESSAGE_LEN == 32);

/// The proof's size against the time to make it: 2 is the middle of leanVM's range.
const LOG_INV_RATE: usize = 2;

#[unsafe(no_mangle)]
extern "C" fn lean_setup(arena: bool) -> bool {
    catch_unwind(|| match arena {
        true => leanvm::setup_prover(),
        false => leanvm::setup_prover_without_arena(),
    })
    .is_ok()
}

#[unsafe(no_mangle)]
unsafe extern "C" fn lean_key_new(seed: *const [u8; 32], first: u32, last: u32) -> *mut XmssSecretKey {
    let seed = unsafe { *seed };
    match catch_unwind(|| key_gen_from_seed(seed, first, last)) {
        Ok(Ok((key, _))) => Box::into_raw(Box::new(key)),
        _ => std::ptr::null_mut(),
    }
}

#[unsafe(no_mangle)]
unsafe extern "C" fn lean_key_decode(data: *const u8, len: usize) -> *mut XmssSecretKey {
    let data = unsafe { slice::from_raw_parts(data, len) };
    // A file whose parts do not fit together has no public key, and reading it panics.
    let key = catch_unwind(|| {
        let key: XmssSecretKey = postcard::from_bytes(data).ok()?;
        key.public_key();
        Some(key)
    });
    match key {
        Ok(Some(key)) => Box::into_raw(Box::new(key)),
        _ => std::ptr::null_mut(),
    }
}

#[unsafe(no_mangle)]
unsafe extern "C" fn lean_key_encode(key: *const XmssSecretKey, out: *mut u8, cap: usize) -> i64 {
    let data = postcard::to_allocvec(unsafe { &*key }).map_err(|e| e.to_string());
    unsafe { reply(data, out, cap) }
}

#[unsafe(no_mangle)]
unsafe extern "C" fn lean_key_free(key: *mut XmssSecretKey) {
    drop(unsafe { Box::from_raw(key) });
}

#[unsafe(no_mangle)]
unsafe extern "C" fn lean_key_info(key: *const XmssSecretKey, public: *mut [u8; 32], slots: *mut [u32; 2]) {
    let key = unsafe { &*key };
    unsafe {
        (*public).copy_from_slice(&key.public_key().as_ssz_bytes());
        *slots = [*key.epoch_range().start(), *key.epoch_range().end()];
    }
}

#[unsafe(no_mangle)]
unsafe extern "C" fn lean_key_prepare(key: *const XmssSecretKey, slot: u32) -> bool {
    let key = unsafe { &*key };
    matches!(
        catch_unwind(std::panic::AssertUnwindSafe(|| key.prepare(slot))),
        Ok(Ok(()))
    )
}

#[unsafe(no_mangle)]
unsafe extern "C" fn lean_key_sign(
    key: *const XmssSecretKey,
    slot: u32,
    message: *const Message,
    signature: *mut [u8; SIGNATURE_SSZ_LEN],
) -> bool {
    let (key, message) = unsafe { (&*key, &*message) };
    match catch_unwind(std::panic::AssertUnwindSafe(|| sign(key, message, slot))) {
        Ok(Ok(s)) => {
            unsafe { (*signature).copy_from_slice(&s.as_ssz_bytes()) };
            true
        }
        _ => false,
    }
}

#[unsafe(no_mangle)]
unsafe extern "C" fn lean_verify(
    public: *const [u8; 32],
    slot: u32,
    message: *const Message,
    signature: *const [u8; SIGNATURE_SSZ_LEN],
) -> bool {
    let (public, message, signature) = unsafe { (&*public, &*message, &*signature) };
    let valid = || {
        let public = XmssPublicKey::from_ssz_bytes(public).ok()?;
        let signature = XmssSignature::from_ssz_bytes(signature).ok()?;
        verify(&public, message, &signature, slot).ok()
    };
    matches!(catch_unwind(valid), Ok(Some(())))
}

/// Proves what `request` asks for. The result is the proof's length, or that of the error's text, negated.
#[unsafe(no_mangle)]
unsafe extern "C" fn lean_prove(request: *const u8, len: usize, out: *mut u8, cap: usize) -> i64 {
    let request = unsafe { slice::from_raw_parts(request, len) }.to_vec();
    let proof = on_prover_thread(move || prove(&request));
    unsafe { reply(proof, out, cap) }
}

#[unsafe(no_mangle)]
unsafe extern "C" fn lean_verify_proof(claims: *const u8, claims_len: usize, proof: *const u8, len: usize) -> bool {
    let (claims, proof) = unsafe {
        (
            slice::from_raw_parts(claims, claims_len),
            slice::from_raw_parts(proof, len),
        )
    };
    let valid = || decode_proof(proof, Reader(claims).claims()?)?.verify().ok();
    matches!(catch_unwind(valid), Ok(Some(())))
}

unsafe fn reply(result: Result<Vec<u8>, String>, out: *mut u8, cap: usize) -> i64 {
    let (data, sign) = match &result {
        Ok(data) if data.len() <= cap => (data.as_slice(), 1),
        Ok(_) => (b"result is too large".as_slice(), -1),
        Err(text) => (text.as_bytes(), -1),
    };
    let n = data.len().min(cap);
    unsafe { std::ptr::copy_nonoverlapping(data.as_ptr(), out, n) };
    sign * n as i64
}

/// Decodes a proof of signatures alone. leanVM's may prove data blobs too, which lean has no use for, and
/// too many of them would stop a proof from being merged with others.
fn decode_proof(data: &[u8], claims: SignatureClaims) -> Option<EthereumProof> {
    let proof = EthereumProof::from_bytes_without_pubkeys(data, claims).ok()?;
    proof.da_commitments().is_empty().then_some(proof)
}

fn prove(request: &[u8]) -> Result<Vec<u8>, String> {
    let mut r = Reader(request);
    let malformed = || "malformed request".to_string();

    let mut signatures = Vec::new();
    for _ in 0..r.number().ok_or_else(malformed)? {
        signatures.push(r.signature().ok_or_else(malformed)?);
    }
    let mut proofs = Vec::new();
    for i in 0..r.number().ok_or_else(malformed)? {
        let claims = r.claims().ok_or_else(malformed)?;
        let len = r.number().ok_or_else(malformed)?;
        let proof = decode_proof(r.take(len).ok_or_else(malformed)?, claims);
        proofs.push(proof.ok_or_else(|| format!("proof {i} cannot be decoded with its claims"))?);
    }
    let only = r.claims().ok_or_else(malformed)?;
    let declare = (!only.xmss.is_empty()).then_some(ClaimSelection {
        signatures: &only,
        da_commitments: &[],
    });

    aggregate(&proofs, signatures, Vec::new(), &[], declare, LOG_INV_RATE)
        .map(|proof| proof.to_bytes_without_pubkeys())
        .map_err(|e| format!("{e:?}"))
}

/// Runs `job` on the one thread that proves. leanVM panics on two proofs at once, and its arena keeps
/// the most memory a proof has needed for each thread that ever made one.
fn on_prover_thread(job: impl FnOnce() -> Result<Vec<u8>, String> + Send + 'static) -> Result<Vec<u8>, String> {
    static JOBS: OnceLock<Sender<Box<dyn FnOnce() + Send>>> = OnceLock::new();
    let jobs = JOBS.get_or_init(|| {
        let (send, receive) = channel::<Box<dyn FnOnce() + Send>>();
        std::thread::spawn(move || receive.into_iter().for_each(|job| job()));
        send
    });
    let (send, receive) = sync_channel(1);
    let run = move || {
        // leanVM panics on a signature that is not valid.
        let result = catch_unwind(std::panic::AssertUnwindSafe(job));
        let _ = send.send(result.unwrap_or_else(|_| Err("the prover panicked".to_string())));
    };
    jobs.send(Box::new(run)).expect("the prover's thread never ends");
    receive.recv().expect("the prover's thread always answers")
}

/// Reads what xmss.go writes: numbers are 4 bytes, little-endian, and a list starts with its length.
struct Reader<'a>(&'a [u8]);

impl<'a> Reader<'a> {
    fn take(&mut self, n: usize) -> Option<&'a [u8]> {
        let (head, rest) = self.0.split_at_checked(n)?;
        self.0 = rest;
        Some(head)
    }

    fn number(&mut self) -> Option<usize> {
        Some(u32::from_le_bytes(self.take(4)?.try_into().ok()?) as usize)
    }

    fn slot_and_message(&mut self) -> Option<(Epoch, Message)> {
        Some((self.number()? as Epoch, self.take(MESSAGE_LEN)?.try_into().ok()?))
    }

    fn public_key(&mut self) -> Option<XmssPublicKey> {
        XmssPublicKey::from_ssz_bytes(self.take(PUB_KEY_SSZ_LEN)?).ok()
    }

    fn signature(&mut self) -> Option<(XmssPublicKey, Epoch, Message, XmssSignature)> {
        let (slot, message) = self.slot_and_message()?;
        let signature = XmssSignature::from_ssz_bytes(self.take(SIGNATURE_SSZ_LEN)?).ok()?;
        Some((self.public_key()?, slot, message, signature))
    }

    /// Reads who signed what. leanVM wants one group for each slot and message, in order, and in it each
    /// key once, in order. A proof made for other claims, or for these in another order, does not verify.
    fn claims(&mut self) -> Option<SignatureClaims> {
        let mut groups: Vec<XmssClaimGroup> = Vec::new();
        for _ in 0..self.number()? {
            let (epoch, message) = self.slot_and_message()?;
            let mut keys = Vec::new();
            for _ in 0..self.number()? {
                keys.push(self.public_key()?);
            }
            match groups.iter_mut().find(|g| (g.epoch, g.message) == (epoch, message)) {
                Some(group) => group.keys.append(&mut keys),
                None => groups.push(XmssClaimGroup { epoch, message, keys }),
            }
        }
        groups.sort_by_key(|g| (g.epoch, g.message));
        for group in &mut groups {
            group.keys.sort();
            group.keys.dedup();
        }
        Some(SignatureClaims {
            xmss: groups,
            sphincs: Vec::new(),
        })
    }
}
