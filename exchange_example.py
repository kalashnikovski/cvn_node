#!/usr/bin/env python3
"""An example of everything an exchange has to do with Covenant Standard
(CVN) keys, addresses and transfers, in one file that needs Python 3 and
nothing else.

    python exchange_example.py selftest
    python exchange_example.py new-key KEY_FILE
    python exchange_example.py address KEY_FILE
    python exchange_example.py check CVN_ADDRESS
    python exchange_example.py build --network NAME --key KEY_FILE --coins COINS_FILE
                                     --pay CVN_ADDRESS=AMOUNT [--pay ...] [--fee AMOUNT]
    python exchange_example.py verify --network NAME TRANSFER_FILE

It is written to be read. Each step of EXCHANGE_GUIDE.md is one short
function here, in the same order. `selftest` holds the steps against answers
worked out by the node: an address, its check digits, a signature, and a
whole transfer as the node wrote it.

It talks to no node and no network. `build` writes a signed transfer to the
screen; handing it to a node is one HTTP request, shown in the guide.

Use it to learn the format, to test your own code against, and on the test
networks. For real value, sign with the P-256 library your platform already
trusts, following the same steps: the arithmetic below is plain Python, and
plain Python does not hide how long a calculation with a private key takes.
"""

import hashlib
import hmac
import json
import os
import secrets
import sys
import time

UNITS_PER_CVN = 100_000_000
SMALLEST_COIN_UNITS = 10_000        # 0.0001 CVN: no smaller coin can be made (the same on every network so far)
MOST_COINS_SPENT = 200              # in one transfer
MOST_COINS_MADE = 50                # in one transfer
MOST_UNITS = 2_100_000_000 * UNITS_PER_CVN   # the largest amount a node reads at all

# ---------------------------------------------------------------------------
# The curve: P-256 (also called secp256r1 and prime256v1)
# ---------------------------------------------------------------------------

P = 0xFFFFFFFF00000001000000000000000000000000FFFFFFFFFFFFFFFFFFFFFFFF
N = 0xFFFFFFFF00000000FFFFFFFFFFFFFFFFBCE6FAADA7179E84F3B9CAC2FC632551
B = 0x5AC635D8AA3A93E7B3EBBD55769886BC651D06B0CC53B0F63BCE3C3E27D2604B
G = (0x6B17D1F2E12C4247F8BCE6E563A440F277037D812DEB33A0F4A13945D898C296,
     0x4FE342E2FE1A7F9B8EE7EB4A7C0F9E162BCE33576B315ECECBB6406837BF51F5)
HALF_N = N >> 1


def _is_hex(text, length):
    """Exactly `length` characters, each one of 0-9 and a-f. Nothing else:
    no capitals, no sign, no spaces."""
    return isinstance(text, str) and len(text) == length and all(c in "0123456789abcdef" for c in text)


def _is_whole(value):
    """A whole number and nothing that merely looks like one: 5, not 5.0,
    not "5" and not True."""
    return type(value) is int


def _add(a, b):
    """Adds two points of the curve. None is the point at infinity."""
    if a is None:
        return b
    if b is None:
        return a
    (x1, y1), (x2, y2) = a, b
    if x1 == x2 and (y1 + y2) % P == 0:
        return None
    if a == b:
        slope = (3 * x1 * x1 - 3) * pow(2 * y1, -1, P) % P
    else:
        slope = (y2 - y1) * pow(x2 - x1, -1, P) % P
    x3 = (slope * slope - x1 - x2) % P
    return x3, (slope * (x1 - x3) - y1) % P


def _times(k, point):
    """A point added to itself k times."""
    result = None
    while k:
        if k & 1:
            result = _add(result, point)
        point = _add(point, point)
        k >>= 1
    return result


def _on_curve(point):
    x, y = point
    return 0 <= x < P and 0 <= y < P and (y * y - (x * x * x - 3 * x + B)) % P == 0


# ---------------------------------------------------------------------------
# Step 1. Keys and addresses
# ---------------------------------------------------------------------------

def public_key_of(private_key_hex):
    """A public key is the point's two coordinates, 64 lower-case hex digits
    each, 128 in all. This is the form written in a transfer."""
    x, y = _times(_private_number(private_key_hex), G)
    return f"{x:064x}{y:064x}"


def _private_number(private_key_hex):
    """Reads a private key. What it is given is never repeated in a message."""
    if not _is_hex(private_key_hex, 64):
        raise ValueError("a private key is 64 characters, each one of 0-9 and a-f")
    d = int(private_key_hex, 16)
    if not 1 <= d < N:
        raise ValueError("that is not a private key for this curve")
    return d


def address_checksum(body):
    """The last 8 digits of an address: a check on the 40 before them."""
    return hashlib.sha256(("CVN address checksum v1|" + body).encode()).hexdigest()[:8]


def address_of(public_key_hex):
    """An address is "CVN_", the first 20 bytes of the SHA-256 of the public
    key as text (its 128 hex characters, not the bytes they stand for), and
    a 4-byte check on those 20: 52 characters in all."""
    if not _is_hex(public_key_hex, 128):
        raise ValueError("a public key is 128 characters, each one of 0-9 and a-f")
    body = hashlib.sha256(public_key_hex.encode()).hexdigest()[:40]
    return "CVN_" + body + address_checksum(body)


def is_address(text):
    """Whether a text is a CVN address. A mistyped address fails this, so
    check every address a customer gives before sending anything to it."""
    if not text.startswith("CVN_"):
        return False
    rest = text[4:]
    if not _is_hex(rest, 48):
        return False
    return rest[40:] == address_checksum(rest[:40])


# ---------------------------------------------------------------------------
# Step 2. What a transfer signs, and its identifier
# ---------------------------------------------------------------------------

def _field(value):
    """Every field is written with its length in front: LENGTH:VALUE|"""
    value = str(value)
    return f"{len(value.encode())}:{value}|"


def signing_text(network, transfer):
    """Everything the sender commits to, as one line of text. The network's
    name is in it, so a transfer made for one network is worthless on any
    other. Amounts are whole numbers of units."""
    text = _field("CVN_TX_V2") + _field(network) + _field(transfer["version"])
    text += _field(transfer["public_key"]) + _field(transfer["timestamp"])
    text += _field(transfer.get("free_will_offering", 0)) + _field(transfer["witness"])
    text += _field(len(transfer["inputs"]))
    for coin in transfer["inputs"]:
        text += _field(coin["source_tx_id"]) + _field(coin["output_index"]) + _field(coin.get("amount_units", 0))
    text += _field(len(transfer["outputs"]))
    for made in transfer["outputs"]:
        text += _field(made["recipient"]) + _field(made["amount"])
    return text


def transfer_id(network, transfer):
    """A transfer's identifier is "TX_" and the SHA-256 of that text."""
    return "TX_" + hashlib.sha256(signing_text(network, transfer).encode()).hexdigest()


# ---------------------------------------------------------------------------
# Step 3. Signing and checking a signature
# ---------------------------------------------------------------------------

def _secret_number(d, digest):
    """The one-time number a signature needs, worked out from the key and the
    message as RFC 6979 describes (HMAC-SHA-256), so that it never depends on
    how good this machine's random numbers are."""
    key_bytes, v, k = d.to_bytes(32, "big"), b"\x01" * 32, b"\x00" * 32
    h1 = (int.from_bytes(digest, "big") % N).to_bytes(32, "big")
    k = hmac.new(k, v + b"\x00" + key_bytes + h1, hashlib.sha256).digest()
    v = hmac.new(k, v, hashlib.sha256).digest()
    k = hmac.new(k, v + b"\x01" + key_bytes + h1, hashlib.sha256).digest()
    v = hmac.new(k, v, hashlib.sha256).digest()
    while True:
        v = hmac.new(k, v, hashlib.sha256).digest()
        candidate = int.from_bytes(v, "big")
        if 1 <= candidate < N:
            return candidate
        k = hmac.new(k, v + b"\x00", hashlib.sha256).digest()
        v = hmac.new(k, v, hashlib.sha256).digest()


def sign(private_key_hex, message):
    """Signs a message: ECDSA on P-256 over the SHA-256 of the message's
    bytes. For a transfer the message is its identifier, the text "TX_...".
    Returns the signature as a transfer carries it: two numbers of 64
    lower-case hex digits with "|" between them. The second is always given
    in its lower form, which is the only form a node accepts."""
    d = _private_number(private_key_hex)
    digest = hashlib.sha256(message.encode()).digest()
    z = int.from_bytes(digest, "big")
    k = _secret_number(d, digest)
    r = _times(k, G)[0] % N
    s = pow(k, -1, N) * (z + r * d) % N
    if r == 0 or s == 0:
        raise ValueError("this message cannot be signed with this key")
    if s > HALF_N:
        s = N - s
    return f"{r:064x}|{s:064x}"


def signature_is_good(public_key_hex, message, signature):
    """Checks a signature the way a node does, form included."""
    if not isinstance(signature, str) or not isinstance(message, str):
        return False
    parts = signature.split("|")
    if len(parts) != 2 or not all(_is_hex(part, 64) for part in parts) or not _is_hex(public_key_hex, 128):
        return False
    r, s = int(parts[0], 16), int(parts[1], 16)
    point = (int(public_key_hex[:64], 16), int(public_key_hex[64:], 16))
    if not (1 <= r < N and 1 <= s <= HALF_N) or not _on_curve(point):
        return False
    z = int.from_bytes(hashlib.sha256(message.encode()).digest(), "big")
    w = pow(s, -1, N)
    result = _add(_times(z * w % N, G), _times(r * w % N, point))
    return result is not None and result[0] % N == r


# ---------------------------------------------------------------------------
# Step 4. Building a transfer
# ---------------------------------------------------------------------------

def units_of(text):
    """Reads an amount in CVN, such as "12.5", into whole units, exactly."""
    whole, _, fraction = text.strip().partition(".")
    digits = whole + fraction
    if not digits or len(digits) > 20 or len(fraction) > 8 or any(c not in "0123456789" for c in digits):
        raise ValueError(f"{text[:30]!r} is not an amount in CVN with at most 8 decimals")
    return int(whole or "0") * UNITS_PER_CVN + int(fraction.ljust(8, "0") or "0")


def cvn_of(units):
    whole, fraction = divmod(units, UNITS_PER_CVN)
    return str(whole) if fraction == 0 else f"{whole}.{fraction:08d}".rstrip("0")


def build_transfer(network, private_key_hex, coins, payments, fee_units, timestamp=None):
    """Builds and signs a transfer.

    coins     the sender's unspent coins, as a node's /utxos lists them. Each
              is spent whole. Its "amount" already counts anything a sweep
              has set aside on it, and is the figure the transfer must state.
    payments  a list of (address, units).
    Every coin a transfer spends must belong to the one key that signs it.
    What is left over goes back to the sender as change, as one more coin.
    Change smaller than the smallest coin cannot be made into a coin and is
    added to the fee, as the project's own wallet does. A transfer makes at
    most 50 coins, so with 50 payments there is no room for change: the
    coins must then add up exactly, and this refuses anything else rather
    than give the difference away.
    """
    public_key = public_key_of(private_key_hex)
    sender = address_of(public_key)
    if not payments or len(payments) > MOST_COINS_MADE:
        raise ValueError(f"a transfer makes 1 to {MOST_COINS_MADE} coins")
    for address, units in payments:
        if not is_address(address):
            raise ValueError(f"{address} is not a CVN address")
        if not _is_whole(units) or not SMALLEST_COIN_UNITS <= units <= MOST_UNITS:
            raise ValueError(f"a payment must be at least {cvn_of(SMALLEST_COIN_UNITS)} CVN, in whole units")
    if not _is_whole(fee_units) or not 0 <= fee_units <= MOST_UNITS:
        raise ValueError("a fee is a whole number of units, nought or more")
    if not isinstance(coins, list):
        raise ValueError("the coins must be a list, as a node's /utxos answers")
    named = set()
    for coin in coins:
        # Amounts are whole units, as a node writes them. A figure in CVN,
        # or with a decimal point, is refused and never rounded.
        if (not isinstance(coin, dict) or not isinstance(coin.get("tx_id"), str) or not coin["tx_id"]
                or not _is_whole(coin.get("output_index")) or coin["output_index"] < 0
                or not _is_whole(coin.get("amount")) or not 1 <= coin["amount"] <= MOST_UNITS):
            raise ValueError("a coin in the list is not as a node's /utxos writes it: "
                             "tx_id, output_index and amount, the amount in whole units")
        if (coin["tx_id"], coin["output_index"]) in named:
            raise ValueError(f"the coin {coin['tx_id']}:{coin['output_index']} is in the list twice")
        named.add((coin["tx_id"], coin["output_index"]))
    needed = sum(units for _, units in payments) + fee_units
    inputs, gathered = [], 0
    for coin in sorted(coins, key=lambda c: (-c["amount"], c["tx_id"], c["output_index"])):
        if gathered >= needed or len(inputs) >= MOST_COINS_SPENT:
            break
        inputs.append({"source_tx_id": coin["tx_id"], "output_index": coin["output_index"],
                       "signature": "", "amount_units": coin["amount"]})
        gathered += coin["amount"]
    if gathered < needed:
        raise ValueError(f"this needs {cvn_of(needed)} CVN and the coins given add up to {cvn_of(gathered)} CVN"
                         f" in the {len(inputs)} largest")
    outputs = [{"recipient": address, "amount": units} for address, units in payments]
    change = gathered - needed
    if change >= SMALLEST_COIN_UNITS:
        if len(outputs) >= MOST_COINS_MADE:
            raise ValueError(f"{cvn_of(change)} CVN would be left over and a transfer with {MOST_COINS_MADE} payments "
                             f"has no room for change. Make {MOST_COINS_MADE - 1} payments, or fewer, in one transfer")
        outputs.append({"recipient": sender, "amount": change})
    else:
        fee_units += change
    transfer = {
        "version": 1,
        "tx_id": "",
        "inputs": inputs,
        "outputs": outputs,
        "signature": "",
        "public_key": public_key,
        "timestamp": int(time.time()) if timestamp is None else timestamp,
        "free_will_offering": fee_units,     # the fee, in units; the field's own name
        "data_size_kb": 0,
        "witness": sender,                   # the sender's address, and nothing else
    }
    transfer["tx_id"] = transfer_id(network, transfer)
    transfer["signature"] = sign(private_key_hex, transfer["tx_id"])
    problem = what_is_wrong_with(network, transfer)
    if problem:
        raise ValueError("the transfer just built is not valid: " + problem)
    return transfer


def what_is_wrong_with(network, transfer):
    """Checks what can be checked of a transfer without the chain: its
    shape, its identifier and its signature. Returns "" if it finds nothing
    wrong. It is at least as strict as a node on every point it checks, and
    a node then looks at the coins, which this cannot."""
    try:
        if not isinstance(transfer, dict):
            return "it is not a transfer"
        if not _is_whole(transfer.get("version")) or transfer["version"] != 1:
            return "its version is not 1"
        if not _is_whole(transfer.get("timestamp")):
            return "its date is not a whole number of seconds"
        if not isinstance(transfer.get("tx_id"), str) or not isinstance(transfer.get("witness"), str):
            return "its identifier or its sender is not text"
        inputs, outputs = transfer.get("inputs") or [], transfer.get("outputs") or []
        if not isinstance(inputs, list) or not isinstance(outputs, list):
            return "its coins are not lists"
        if not 1 <= len(inputs) <= MOST_COINS_SPENT:
            return f"it spends {len(inputs)} coins (1 to {MOST_COINS_SPENT} allowed)"
        if not 1 <= len(outputs) <= MOST_COINS_MADE:
            return f"it makes {len(outputs)} coins (1 to {MOST_COINS_MADE} allowed)"
        if transfer.get("data_size_kb", 0) != 0 or transfer.get("extra"):
            return "it carries a field that is not part of the format"
        seen = set()
        for coin in inputs:
            if not isinstance(coin, dict) or coin.get("signature", ""):
                return "a coin it spends carries a signature of its own, which is not part of the format"
            name, index, stated = coin.get("source_tx_id"), coin.get("output_index"), coin.get("amount_units", 0)
            if not isinstance(name, str) or not _is_whole(index) or not _is_whole(stated):
                return "a coin it spends is not named by text and whole numbers"
            if not name or len(name.encode()) > 200 or index < 0 or (name, index) in seen:
                return "a coin it spends is named wrongly or twice"
            seen.add((name, index))
        for made in outputs:
            if not isinstance(made, dict) or not isinstance(made.get("recipient"), str) or not is_address(made["recipient"]):
                return "a coin it makes is not made out to a CVN address"
            if not _is_whole(made.get("amount")):
                return "an amount in it is not a whole number of units"
            if made["amount"] < SMALLEST_COIN_UNITS:
                return f"it makes a coin smaller than {cvn_of(SMALLEST_COIN_UNITS)} CVN"
            if made["amount"] > MOST_UNITS:
                return "it makes a coin larger than can exist"
        fee = transfer.get("free_will_offering", 0)
        if not _is_whole(fee) or not 0 <= fee <= MOST_UNITS:
            return "its fee is not a whole number of units, or is below nought or more than can exist"
        if not _is_hex(transfer.get("public_key"), 128):
            return "its public key is not 128 characters of 0-9 and a-f"
        if transfer["witness"] != address_of(transfer["public_key"]):
            return "its sender field is not the address of its public key"
        if transfer["tx_id"] != transfer_id(network, transfer):
            return "its identifier does not match its contents (or it was made for another network)"
        if not signature_is_good(transfer["public_key"], transfer["tx_id"], transfer["signature"]):
            return "its signature does not match its public key, or is not in the one accepted form"
    except (KeyError, TypeError, ValueError, AttributeError) as problem:
        return f"it cannot be read ({type(problem).__name__})"
    return ""


# ---------------------------------------------------------------------------
# A check of every step above against answers worked out by the node
# ---------------------------------------------------------------------------

# A transfer exactly as the node wrote it, and the SHA-256 of the text the
# node says it signs. From the project's answer key, made by the node's own
# code at commit beae5f9 with the published test key.
NODE_TRANSFER = (
    '{"version":1,"tx_id":"TX_eea5943c3b3a5d2c4639c7d82bf6d92b7ad33b4f23cf07421d14f860f2d1ea55","inpu'
    'ts":[{"source_tx_id":"TX_COINBASE_H1_36d74c56ca351e5626be3b7506c2aa2abf2341395b836e8f90e6ade10a1'
    '1c324","output_index":0,"signature":"","amount_units":5000000000}],"outputs":[{"recipient":"CVN_'
    '96ecce3d989a93f3507b61ce8247a2cc4a8807245a26f85b","amount":5000000000}],"signature":"0cf3e3f048f'
    'e8856e431a6e55c21294c594f1870d8b128a70e0e0b38d2765c25|6ac676f4b2046471fff83389e21af3f4ea683ad007'
    'dd622c3b461346c76fc2e0","public_key":"4d28d4e3447fbaae8e0f9316a4db67a04984061ae4925c45454bf65f0f'
    'd567d36147bc1e1bb3f0e78295caad8db3a49c5d20f054b3098cfbf5ffe994b1a1f88e","timestamp":1794614500,"'
    'free_will_offering":0,"data_size_kb":0,"witness":"CVN_55b255da6a9986f38d1c06ce4fdadc753ebe36d44c'
    '532fdc"}'
)
NODE_TRANSFER_TEXT_SHA256 = "eea5943c3b3a5d2c4639c7d82bf6d92b7ad33b4f23cf07421d14f860f2d1ea55"


def selftest():
    """Known answers from the node's own code (its answer key, made at commit
    beae5f9). The key used is a published test key that must never hold
    coins: its private key is the SHA-256 of a sentence."""
    private_key = hashlib.sha256(b"CVN answer key, never to hold coins: alice").hexdigest()
    public_key = ("4d28d4e3447fbaae8e0f9316a4db67a04984061ae4925c45454bf65f0fd567d3"
                  "6147bc1e1bb3f0e78295caad8db3a49c5d20f054b3098cfbf5ffe994b1a1f88e")
    address = "CVN_55b255da6a9986f38d1c06ce4fdadc753ebe36d44c532fdc"
    checks = [
        ("a public key from a private key", public_key_of(private_key), public_key),
        ("an address from a public key", address_of(public_key), address),
        ("the check digits of an address", address_checksum("0" * 40), "2024c2a7"),
        ("a true address is taken", is_address(address), True),
        ("an address with one digit changed is refused", is_address(address[:-1] + "d"), False),
        ("an address in capitals is refused", is_address("CVN_" + address[4:].upper()), False),
        ("a signature",
         sign(private_key, "TX_" + "ab" * 32),
         "8056b67e4ddf78f3bd10f4c6e49b41aadad0bd96e7428c96e780a760513a0a84|"
         "2228d72d41dc195d0465976da95dc440d2a34ec99da05f953cf3041ca88b8a2e"),
        ("that signature is good",
         signature_is_good(public_key, "TX_" + "ab" * 32,
                           "8056b67e4ddf78f3bd10f4c6e49b41aadad0bd96e7428c96e780a760513a0a84|"
                           "2228d72d41dc195d0465976da95dc440d2a34ec99da05f953cf3041ca88b8a2e"), True),
        ("its mirror image, equally true in arithmetic, is refused",
         signature_is_good(public_key, "TX_" + "ab" * 32,
                           "8056b67e4ddf78f3bd10f4c6e49b41aadad0bd96e7428c96e780a760513a0a84|"
                           f"{N - 0x2228d72d41dc195d0465976da95dc440d2a34ec99da05f953cf3041ca88b8a2e:064x}"), False),
        ("an amount read exactly", units_of("12.00000001"), 1_200_000_001),
    ]
    coin = {"tx_id": "TX_COINBASE_H1_36d74c56ca351e5626be3b7506c2aa2abf2341395b836e8f90e6ade10a11c324",
            "output_index": 0, "amount": 5_000_000_000}
    built = build_transfer("devnet", private_key, [coin],
                           [("CVN_96ecce3d989a93f3507b61ce8247a2cc4a8807245a26f85b", 2_000_000_000)],
                           100_000, timestamp=1_794_615_756)
    checks += [
        ("a transfer built here passes its own check", what_is_wrong_with("devnet", built), ""),
        ("its change goes back to the sender", built["outputs"][-1], {"recipient": address, "amount": 2_999_900_000}),
        ("made for one network, it is refused on another",
         what_is_wrong_with("cvn_testnet", built) != "", True),
    ]
    # A whole transfer exactly as the node wrote it, from the same answer key
    # ("one coin paid whole to one address, with no fee").
    node_wrote = json.loads(NODE_TRANSFER)
    checks += [
        ("the text a transfer signs, as the node wrote it",
         hashlib.sha256(signing_text("devnet", node_wrote).encode()).hexdigest(), NODE_TRANSFER_TEXT_SHA256),
        ("a transfer's identifier, as the node worked it out", transfer_id("devnet", node_wrote), node_wrote["tx_id"]),
        ("the node's transfer is found sound", what_is_wrong_with("devnet", node_wrote), ""),
        ("the same transfer signed here is the node's, to the letter",
         sign(private_key, node_wrote["tx_id"]), node_wrote["signature"]),
        ("the guide's worked example has the identifier the guide gives", built["tx_id"],
         "TX_652286d7986d03ec8fc87b21ffdacc71ffc8319d1bbc6a4455dd482339355aa5"),
        ("an amount with a decimal point where units belong is refused",
         what_is_wrong_with("devnet", dict(node_wrote, timestamp=float(node_wrote["timestamp"]))) != "", True),
    ]
    try:
        build_transfer("devnet", private_key, [dict(coin, amount=100 * UNITS_PER_CVN)],
                       [(address, UNITS_PER_CVN)] * 50, 0, timestamp=1)
        refused = False
    except ValueError:
        refused = True
    checks.append(("fifty payments with change left over are refused, not paid to the miner", refused, True))
    failed = 0
    for name, got, wanted in checks:
        ok = got == wanted
        failed += not ok
        print(("PASS  " if ok else "FAIL  ") + name + ("" if ok else f"\n      got    {got}\n      wanted {wanted}"))
    print()
    print("Every step agrees." if not failed else f"{failed} steps do NOT agree.")
    return 1 if failed else 0


# ---------------------------------------------------------------------------
# The commands
# ---------------------------------------------------------------------------

def read_key(path):
    """Reads a key file. Nothing of what the file holds is ever shown."""
    key = open(path, encoding="utf-8").read().strip().lower()
    if not _is_hex(key, 64):
        raise ValueError(f"{path} does not hold a private key (64 characters of 0-9 and a-f on one line)")
    return key


# Which options each command takes, and how many other words.
COMMANDS = {
    "selftest": ((), 0),
    "new-key": ((), 1),
    "address": ((), 1),
    "check": ((), 1),
    "build": (("network", "key", "coins", "fee", "pay"), 0),
    "verify": (("network",), 1),
}


def main(arguments):
    if not arguments or arguments[0] in ("-h", "--help", "help"):
        print(__doc__)
        return 0
    command, rest = arguments[0], arguments[1:]
    if command not in COMMANDS:
        print(f"{command} is not a command this example knows. Run it with --help.")
        return 2
    known, words = COMMANDS[command]
    options, plain, pays = {}, [], []
    while rest:
        word = rest.pop(0)
        if not word.startswith("--"):
            plain.append(word)
            continue
        name = word[2:]
        if name not in known:
            raise ValueError(f"{word} is not an option of {command}")
        if not rest or rest[0].startswith("--"):
            raise ValueError(f"{word} needs a value after it")
        if name == "pay":
            pays.append(rest.pop(0))
        elif name in options:
            raise ValueError(f"{word} was given twice")
        else:
            options[name] = rest.pop(0)
    if len(plain) != words:
        raise ValueError(f"{command} takes {words} name{'s' if words != 1 else ''} after it; see --help")
    for needed in {"build": ("network", "key", "coins"), "verify": ("network",)}.get(command, ()):
        if needed not in options:
            raise ValueError(f"{command} needs --{needed}")

    if command == "selftest":
        return selftest()
    if command == "new-key":
        # Made from the operating system's own source of randomness, and
        # never shown. The file is new (an existing one is never written
        # over). On Linux and macOS only its owner can read it. On Windows
        # it has the permissions of the folder it is in: choose the folder.
        key = f"{secrets.randbelow(N - 1) + 1:064x}"
        descriptor = os.open(plain[0], os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(descriptor, "w", encoding="utf-8") as out:
            out.write(key + "\n")
        print("The key is in", plain[0], "and was not shown. Keep that file safe, and a copy of it safer.")
        print("Its address:", address_of(public_key_of(key)))
        return 0
    if command == "address":
        print(address_of(public_key_of(read_key(plain[0]))))
        return 0
    if command == "check":
        good = is_address(plain[0])
        print("That is a CVN address." if good else "That is NOT a CVN address.")
        return 0 if good else 1
    if command == "build":
        coins = json.load(open(options["coins"], encoding="utf-8")) or []
        if not pays:
            raise ValueError("build needs at least one --pay ADDRESS=AMOUNT")
        payments = []
        for pay in pays:
            address, equals, amount = pay.partition("=")
            if not equals:
                raise ValueError("--pay is written ADDRESS=AMOUNT, the amount in CVN")
            payments.append((address, units_of(amount)))
        transfer = build_transfer(options["network"], read_key(options["key"]), coins, payments,
                                  units_of(options.get("fee", "0")))
        # The transfer alone goes to the output, so that it can be sent on
        # to a file. What it does is said beside it, on the error stream.
        paid = sum(units for _, units in payments)
        spent = sum(coin["amount_units"] for coin in transfer["inputs"])
        fee = transfer["free_will_offering"]
        print(f"Spends {len(transfer['inputs'])} coins worth {cvn_of(spent)} CVN: pays {cvn_of(paid)} CVN to "
              f"{len(payments)} address{'es' if len(payments) != 1 else ''}, returns {cvn_of(spent - paid - fee)} CVN "
              f"to the sender, and leaves a fee of {cvn_of(fee)} CVN.", file=sys.stderr)
        print(json.dumps(transfer, separators=(",", ":")))
        return 0
    if command == "verify":
        transfer = json.load(open(plain[0], encoding="utf-8"))
        problem = what_is_wrong_with(options["network"], transfer)
        print("The transfer is sound, as far as can be told without the chain." if not problem
              else "The transfer is NOT sound: " + problem)
        return 1 if problem else 0
    return 2


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except (ValueError, OSError) as problem:
        print("Not done:", problem)
        sys.exit(2)
    except (KeyError, IndexError, TypeError, AttributeError, OverflowError) as problem:
        # Said without the details, which could hold what was read.
        print(f"Not done: something given was not in the form expected ({type(problem).__name__}).")
        sys.exit(2)
