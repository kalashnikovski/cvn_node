# Adding Covenant Standard (CVN) to an exchange

This guide is for the engineers of an exchange, or of any service that takes CVN in and pays it out for other people.

Covenant Standard is written from scratch. It is not a copy of Bitcoin, Monero or any other chain, so the wallet program you already run for those families does not speak to it. This guide is meant to be everything you need in its place. It covers the four things an exchange does:

1. make deposit addresses, and check an address a customer gives you (section 3);
2. see deposits (section 4);
3. know when a deposit is final (section 5);
4. send withdrawals (section 6).

> **Status.** The main network has not started, and nothing in this project has a price. The rules described here run today on a development network, which since 11 December 2026 is run by the Rust writing of CVN (https://github.com/kalashnikovski/cvn_rust) and cannot be joined with this program, and next on a public test, the CVN Testnet, whose coins have no value. Do not list or sell the coins of a test network. The guide is written now so that it can be tried on the test networks; the main network will work the same way.

Every statement in it was checked against the program's code at the commit that added this file. What has not been tried is said in section 10.

## 1. What is different from the chains you know

| | |
|---|---|
| The program | One program, `cvn_node`, is the node. There is no separate wallet service and no JSON-RPC. A node answers plain HTTP requests with JSON |
| Signing | A node never signs for whoever asks. You build and sign a transfer yourself and hand it in. Section 6 gives the format in full, and `exchange_example.py` is a working example of it |
| Coins | Like Bitcoin, value is held in unspent coins, each made by one transaction and spent whole by another |
| Amounts | 1 CVN is 100,000,000 units. Every amount a node reads or writes is a whole number of units. The smallest coin that can exist is 10,000 units (0.0001 CVN) |
| Blocks | One about every 45 seconds |
| Addresses | One address is one key. There is no scheme for deriving many addresses from one seed, and no memo or tag: a transfer carries nothing but coins. So each customer needs an address of their own |
| Who can spend together | A transfer is signed by one key and can spend only that key's coins. Coins at two addresses cannot be spent in one transfer |
| Fees | Chosen by the sender. Nought is allowed |
| Replaced blocks | A node will not replace more than 100 of its own most recent blocks, whatever chain it is shown. The blocks a node downloads when it starts are the exception, until another node has vouched for them (section 5) |
| Coins left unmoved | A coin not spent for seven years has a fifth set aside on it (section 7). This matters for reserves kept untouched for years, and for nothing else |

## 2. The network, and running a node

| | CVN Testnet | Development network |
|---|---|---|
| Name, as the program and every signature use it | `cvn_testnet` | `devnet` |
| Node to node | port 18080 | port 28080 |
| HTTP: blocks, coins, handing in transfers | port 18081 | port 28081 |
| Status | has not started; its start will be announced as a Bitcoin block height | running; may be started afresh at any time |

The main network will have a name and ports of its own, published with its start.

**Run your own node.** Everything in this guide can be done against any node, but only your own node's answers are yours to rely on.

- Build it from a tagged release and check what you built against the release's published sums: [Installation_Guide.md](Installation_Guide.md), section 11. The programs can be rebuilt from the source to the same bytes.
- Start it so that it does not mine and is not announced to other nodes:

  ```
  ./cvn_node --network cvn_testnet --no-mining --private
  ```

  A private node takes its chain from the network's seeds and from any node you name with `--connect HOST`, and asks other nodes not to pass its address on.
- **Keep the HTTP port to yourself.** It needs no password, because everything it gives out is public and a node signs nothing. But some of its answers are costly to make, so let only your own machines reach it.
- On a server, `deploy/install_seed.sh` sets a node up as a service under a user of its own ([Installation_Guide.md](Installation_Guide.md), "Running a node that does not mine"). Give it the release to build, or it builds the newest source: `CVN_VERSION=TAG bash install_seed.sh cvn_testnet`. That script is written for a public node: it opens both ports to the world and does not pass `--private`. For an exchange's node, close the HTTP port to outside afterwards and add `--private` to the service's command. Running the script again undoes both changes.
- The development network has no seeds built into the program. To join it a node must be given the other machines' addresses: [Installation_Guide.md](Installation_Guide.md), "Joining the development network".
- `./cvn_node --network NAME --show-genesis` prints the Bitcoin block the network started from and the identifier of its first block. Compare the first block's identifier with what the project publishes, and with `GET /blockhash?height=0` on your node.

**Is your node in step?** A node that has fallen behind, or been cut off, will tell you that a deposit has not arrived, or that it has fewer blocks on top of it than it really has. Before you rely on your node, compare it with two others that you do not run:

1. `GET /tip` on each. It answers `{"current_height": 9604, "block_hash": "babe...7d27", "timestamp": 1796210407, "total_work": "9849741828"}`.
2. The heights should be within a block or two of each other.
3. Take the lowest of the three heights, less a few blocks, and ask each node `GET /blockhash?height=THAT`. All three must give the same identifier. If yours differs, your node is on a branch the others are not on: stop crediting deposits and paying withdrawals until it is not.

Two things to know about that comparison.

- **Today every seed is run by the project's maintainer** (the [README](README.md) lists them), and a private node takes its chain from the seeds. Comparing a private node with two seeds compares it with where its blocks came from. It shows that your node has not fallen behind. It does not show that anyone but the maintainer agrees. For that, compare with a node somebody else runs, such as an explorer or another service's node, and name such a node to your own with `--connect HOST` so that it has a second source. This will matter less as others run seeds; it is said here because it is true now.
- **A node left behind on a dead branch does not come back by itself.** If the other chain parts from your node's more than 100 blocks back, your node keeps its own, and its log says so in a line that starts `[REORG LIMIT]`. The cure is the one that line gives: stop the node, delete its chain file and start it again, so that it downloads the chain afresh. Then section 5's rule for a node that has just started applies.

## 3. Addresses

An address looks like this:

```
CVN_55b255da6a9986f38d1c06ce4fdadc753ebe36d44c532fdc
```

It is `CVN_` and 48 lower-case hex characters: 52 characters in all. It is made from a public key in three steps.

1. **The key.** A private key is a number for the P-256 curve (also called secp256r1 and prime256v1), written as 64 hex characters. Its public key is the point's two coordinates, each written as 64 lower-case hex characters, one after the other: 128 characters, with nothing in front.
2. **The body.** Take the SHA-256 of the public key *as text*: the 128 characters themselves, not the 64 bytes they stand for. The first 20 bytes of the result, in hex, are the 40 characters of the body.
3. **The check.** Take the SHA-256 of the text `CVN address checksum v1|` followed by the 40 characters of the body. The first 4 bytes of the result, in hex, are the 8 check characters.

The address is `CVN_`, the body, the check.

For the public key

```
4d28d4e3447fbaae8e0f9316a4db67a04984061ae4925c45454bf65f0fd567d36147bc1e1bb3f0e78295caad8db3a49c5d20f054b3098cfbf5ffe994b1a1f88e
```

the body is `55b255da6a9986f38d1c06ce4fdadc753ebe36d4`, the check is `4c532fdc`, and the address is the one shown above. (That key is a published test key. Its private key is the SHA-256 of the sentence `CVN answer key, never to hold coins: alice`. Never send it anything.)

**Checking an address a customer gives you.** An address is valid if it starts with `CVN_`, the rest is exactly 48 characters of `0-9` and `a-f`, and the last 8 are the check of the first 40. Capital letters are not valid. Check every withdrawal address before you send to it. The check catches a mistyped address: about one mistake in four billion would pass. The rules of the chain refuse to make a coin out to anything that is not an address, so a transfer to a mistyped address is turned away by the node and nothing is lost; but it is turned away only after you have built it.

**One address for each customer.** There is no memo or tag, so the address is the only thing that says whose a deposit is. Make a new key for each customer and keep it. There is no master key from which the others follow: every address has a key of its own, and each must be backed up. (The project's own wallet writes a key as 24 words. Those words are the key's 256 bits in the BIP39 word list; they are not a BIP39 seed, and nothing is derived from them.)

`python exchange_example.py new-key FILE` makes a key and prints its address, `address FILE` prints the address of a key you have, and `check ADDRESS` checks one.

## 4. Seeing deposits

Read every block as it arrives and look for coins made out to your addresses.

**Reading blocks.** `GET /blocks/batch?start=N` answers a list of whole blocks from height N on: up to 512 of them, fewer when they are large. An answer of full blocks can run past ten megabytes of JSON. When there are none from N on it answers `null`. Ask `GET /tip` every few seconds; when its height is past the last block you have read, ask for the blocks from there.

A block, with the parts that matter to you (this is block 2,095 of the development network, with the fields you do not need left out):

```json
{
  "current_height": 2095,
  "timestamp": 1795872089,
  "prev_hash": "725fa4502e048654c5a6e4e869dfd47a10f2a78f8ddbba27c98d08f2c652bc32",
  "block_hash": "0a24f7330400e4b5f932ed80c18bcd73a23209c8b6e6b79b655a1d91d5bfa0ee",
  "transactions": [
    {
      "tx_id": "TX_COINBASE_H2095_0d56dbd70664cff7ad78c05cdbe766b8150fd18d5da03bda0ee92647067fe762",
      "inputs": [],
      "outputs": [
        {"recipient": "CVN_254b6c9945731953524f40a9b1a6fb0ae578f75cdcf5a024", "amount": 5000000000}
      ]
    },
    {
      "tx_id": "TX_20c42704e58e790ca2b4c9a13ca6f73c39d67e69beea6648cec2e6374a1ba1a7",
      "inputs": [
        {"source_tx_id": "TX_300940234acf3ed12d76fd11be2e4d480faf3a0b34e2cf6ad41bc8a6633bfe3b", "output_index": 0, "amount_units": 1000000000000},
        {"source_tx_id": "TX_3b16b7cfe6d5342176257aa10249b86ad3dbc72d9352da663745d4732abc0b9b", "output_index": 0, "amount_units": 1000000000000}
      ],
      "outputs": [
        {"recipient": "CVN_e3888c908dcbc14b70e02f0ea75548781265f001aad05dba", "amount": 1500000000000},
        {"recipient": "CVN_254b6c9945731953524f40a9b1a6fb0ae578f75cdcf5a024", "amount": 500000000000}
      ],
      "free_will_offering": 0,
      "witness": "CVN_254b6c9945731953524f40a9b1a6fb0ae578f75cdcf5a024"
    }
  ]
}
```

- `current_height` is the block's height, `block_hash` its identifier, `prev_hash` the identifier of the block before it, `timestamp` its date in seconds since 1 January 1970.
- The first transaction of every block is its **reward**. It spends nothing and pays the block's new coins and fees, to as many as 50 addresses when a pool mined the block. A reward's outputs are coins like any other. If a customer mines to a deposit address, or is paid there by a pool, the deposit arrives in a reward: do not skip the first transaction.
- Every other transaction is a **transfer**. `witness` is the address that signed it, and `free_will_offering` is its fee in units.
- An output's place in its list, counted from 0, is its index. **A coin is named by its transaction's identifier and its index.** A transfer may pay the same address in two outputs; they are two coins. Record a deposit under both, so that reading a block twice never credits it twice.
- One caution about rewards. A transfer's identifier is the hash of its contents. A reward's is not: it is `TX_COINBASE_H`, the height, and digits its miner chose. Two competing blocks at one height can carry rewards with the same identifier and different payments. So when a block is replaced, delete what you recorded from it and read the new block afresh (the steps below). Never keep an old row because a new one has the same name.

**What to keep for each deposit:** the transaction's identifier, the output's index, the address, the amount in units, the block's height and the block's identifier. Keep, too, the identifier of every block you have read, by height: it is your own record of the chain, and sections 4 and 5 count from it.

**When your node replaces blocks.** A node moves to a competing branch when that branch has more work behind it, and the blocks it had on the old branch are gone. A deposit in one of them is gone with it until, and unless, the transfer is mined again on the new branch. So:

1. Keep the identifier of every block you have read, by height. (The last 100 are not always enough: see section 5 on a node that has just started.)
2. Check every block of every answer before you take anything from it: block N must name your block N-1 as its `prev_hash`, and each block after it in the same answer must name the one before. A node reads the blocks of an answer one at a time, so an answer made while it was changing branch can break in the middle.
3. If a block does not fit, your node has replaced blocks. Walk down, asking `GET /blockhash?height=H`, until the node's identifier is the one you hold for that height. (It answers 404 for a height it has no block at, which can happen for a moment during a change. Ask again.)
4. Delete every deposit you recorded in a block above that height, and your record of those blocks, and read the node's blocks from there.

A deposit you credit only when it is final (section 5) is not taken back this way.

**Do not ask the node for each customer's coins.** `GET /utxos?address=A` lists an address's coins, and section 6 uses it for your own paying address. But to make one such list a node reads every unspent coin on the chain, and it allows each caller ten in quick succession and then one every two seconds. Thousands of deposit addresses cannot be watched that way. Reading blocks can. (`GET /audit?address=A` gives an address's balance alone. A balance does not say which deposits made it up, or when.)

**Or use the explorer.** The block explorer is a separate program that keeps an index of every transaction and address, and answers JSON: `/api/address/ADDRESS` lists an address's coins and transactions, and `/api/tx/IDENTIFIER` gives a transaction with `blocks_on_top`. Its source is at https://github.com/kalashnikovski/cvn_explorer. Run your own beside your node if you use it for deposits. Do not credit money on the word of an explorer somebody else runs.

## 5. When a deposit is final

**The project's advice: credit a deposit when 100 blocks stand on top of the block it is in.** That is about 75 minutes.

It is the one figure the program itself stands behind. A node will not replace more than 100 of its own most recent blocks, however much work a competing chain shows. With the block at height H and your node's newest block at H + 100 or higher, replacing block H would mean replacing 101 blocks, and your node refuses.

**That protection has a condition, and an exchange must know it.** It covers blocks your node received one at a time while it was running in step with the network. It does not at first cover the blocks a node downloads when it starts.

- When a node starts and catches up, it takes those blocks from one source, usually a seed, and nobody else has vouched for them. So they, and every block that follows, are left out of the count until the download is *settled*. Until then the node will follow a chain with more work however far back it parts, down to the height the node had when it started.
- The download is settled when another node is seen to hold the same chain: for most nodes, one that is not a seed; for a node started with `--private`, which asks only the seeds, two different seeds. The node's log then says `... the same chain as this one, up to block #N`. A private node that can reach only one seed never gets there. (A node that had nothing to download says the same line at once.)
- From then on, every block above N is counted as it arrives. The blocks at N and below that came in the download are never counted. They are protected only by the blocks that have arrived since: once more than 100 have, a change that reaches back into them is refused.

So the rule, in full:

1. After you start or restart your node, wait for the line `... the same chain as this one, up to block #N` in its log. Until it appears, treat nothing as final.
2. A deposit in a block **above N** is final when 100 blocks stand on top of its block.
3. A deposit in block **N or below** is final when your node's newest block is above N + 100.
4. In both cases, count on your own record: ask `GET /tip` first, then check that your node's block at the deposit's height (`GET /blockhash?height=H`) is still the one you recorded. In that order. Asked the other way round, a change of branch between the two questions can slip through.

A node that runs without stopping meets this rule by doing nothing. It matters on the day you first start a node, and after every restart.

More to weigh:

- Any figure lower than 100 is a judgement about how much mining power an attacker could bring against a young network. The project does not make that judgement for you. The figure may be lowered later, by announcement, when the network has real mining power behind it.
- The advice holds only if your node is in step with the network (section 2). A node that has been cut off and fed a private chain counts blocks on that chain. Compare with other nodes before crediting large deposits, and on a timer.
- This is advice to an operator, not a promise.

A mining reward needs no longer wait than any other coin. The rules let a reward be spent in the very next block, so treat a reward that arrives at a deposit address like any other deposit.

## 6. Sending withdrawals

You build a transfer, sign it on a machine that holds the key, and hand it to a node. `exchange_example.py` does each step below and can be read beside this section.

### 6.1 The coins you will spend

`GET /utxos?address=YOUR_PAYING_ADDRESS` lists that address's unspent coins, largest first:

```json
[
  {"tx_id": "TX_20c42704e58e790ca2b4c9a13ca6f73c39d67e69beea6648cec2e6374a1ba1a7", "output_index": 0, "amount": 1500000000000, "sweep_at": 4907695},
  {"tx_id": "TX_COINBASE_H998_34bf19fbaae908862d66b0890d8f9f726cedf2b4eab2013688ce0d9b02df83eb", "output_index": 0, "amount": 5000000000, "sweep_at": 4906598}
]
```

- `amount` is what spending the coin gives, in units, and is the figure your transfer must state for it.
- `sweep_at`, and `held_units` when it is there, are about the seven-year rule (section 7). `amount` already counts `held_units`.
- A coin that a waiting transfer is already spending is left out of the list.

A coin is spent whole. Choose coins that add up to at least what you are paying plus the fee, and send what is left over back to yourself as one more output (change). Change of less than 10,000 units cannot be made into a coin: add it to the fee, as the project's own wallet does, or choose other coins.

### 6.2 The transfer

```json
{
  "version": 1,
  "tx_id": "TX_652286d7986d03ec8fc87b21ffdacc71ffc8319d1bbc6a4455dd482339355aa5",
  "inputs": [
    {"source_tx_id": "TX_COINBASE_H1_36d74c56ca351e5626be3b7506c2aa2abf2341395b836e8f90e6ade10a11c324", "output_index": 0, "signature": "", "amount_units": 5000000000}
  ],
  "outputs": [
    {"recipient": "CVN_96ecce3d989a93f3507b61ce8247a2cc4a8807245a26f85b", "amount": 2000000000},
    {"recipient": "CVN_55b255da6a9986f38d1c06ce4fdadc753ebe36d44c532fdc", "amount": 2999900000}
  ],
  "signature": "3737616671c4697d6e13f145cc60519c0a5a8ea5d78933f2de3ae9229062d47b|31c4153dea9252b2ac09bc7a2ce064f78ce97b6cbf7f4505f1c2afb7045a06b3",
  "public_key": "4d28d4e3447fbaae8e0f9316a4db67a04984061ae4925c45454bf65f0fd567d36147bc1e1bb3f0e78295caad8db3a49c5d20f054b3098cfbf5ffe994b1a1f88e",
  "timestamp": 1794615756,
  "free_will_offering": 100000,
  "data_size_kb": 0,
  "witness": "CVN_55b255da6a9986f38d1c06ce4fdadc753ebe36d44c532fdc"
}
```

This one spends a coin of 50 CVN, pays 20 CVN to one address, returns 29.999 CVN to the sender and leaves 0.001 CVN as the fee. It was made with the published test key of section 3, for the development network.

| Field | What it must hold |
|---|---|
| `version` | `1` |
| `inputs` | The coins spent, 1 to 200 of them, each once. `source_tx_id` and `output_index` name the coin. `amount_units` is the coin's `amount` from `/utxos`, exactly. `signature` is empty: the transfer has one signature, below |
| `outputs` | The coins made, 1 to 50 of them. `recipient` is a valid address. `amount` is in units, at least 10,000 |
| `public_key` | The sender's public key, 128 lower-case hex characters |
| `witness` | The sender's address: the address of `public_key`, and nothing else |
| `timestamp` | The date you made it, in seconds since 1 January 1970. It is signed, and a node does not judge it |
| `free_will_offering` | The fee, in units. It must be exactly what the inputs add up to, less what the outputs add up to. Nought is allowed |
| `data_size_kb` | `0` |
| `tx_id` | The transfer's identifier (6.3) |
| `signature` | The signature (6.4) |

Write the field names exactly as shown, in lower case, each once, and add no others. A node will not catch a slip here for you: it passes over a field it does not know, reads a name without regard to capitals, and takes the last of a name given twice. Every coin the transfer spends must belong to the key that signs it.

### 6.3 The identifier

First write everything the sender commits to as one line of text. Each field is written as its length in bytes, a colon, the field, and a bar: `LENGTH:FIELD|`. In this order:

1. the text `CVN_TX_V2`
2. the network's name (`devnet`, `cvn_testnet`)
3. `version`
4. `public_key`
5. `timestamp`
6. `free_will_offering`
7. `witness`
8. the number of inputs; then for each input, in order: `source_tx_id`, `output_index`, `amount_units`
9. the number of outputs; then for each output, in order: `recipient`, `amount`

Numbers are written in plain decimal digits. For the transfer above the text is (one line, broken here to fit):

```
9:CVN_TX_V2|6:devnet|1:1|128:4d28d4e3447fbaae8e0f9316a4db67a04984061ae4925c45454bf65f0fd567d3
6147bc1e1bb3f0e78295caad8db3a49c5d20f054b3098cfbf5ffe994b1a1f88e|10:1794615756|6:100000|
52:CVN_55b255da6a9986f38d1c06ce4fdadc753ebe36d44c532fdc|1:1|
79:TX_COINBASE_H1_36d74c56ca351e5626be3b7506c2aa2abf2341395b836e8f90e6ade10a11c324|1:0|
10:5000000000|1:2|52:CVN_96ecce3d989a93f3507b61ce8247a2cc4a8807245a26f85b|10:2000000000|
52:CVN_55b255da6a9986f38d1c06ce4fdadc753ebe36d44c532fdc|10:2999900000|
```

The identifier is `TX_` and the SHA-256 of that text, in lower-case hex:

```
TX_652286d7986d03ec8fc87b21ffdacc71ffc8319d1bbc6a4455dd482339355aa5
```

The network's name is part of the text. A transfer made for one network has a different identifier, and no valid signature, on any other.

### 6.4 The signature

Sign the identifier: the text `TX_652286...5aa5` itself, 67 characters.

- ECDSA on the P-256 curve, over the SHA-256 of that text's bytes. This is what most libraries do when asked to sign a message with ECDSA and SHA-256.
- Write the signature's two numbers, r and s, each as exactly 64 lower-case hex characters, with a bar between them: `r|s`. Not DER, not base64.
- **s must be in its lower half.** Every ECDSA signature has a twin with the same r and with n - s in place of s, where n is the order of the curve. Both are true signatures, and a node accepts only the one whose s is at most n / 2. Many libraries give either. If yours gives an s above

  ```
  7fffffff800000007fffffffffffffffde737d56d38bcf4279dce5617e3192a8
  ```

  replace it with n - s, where n is

  ```
  ffffffff00000000ffffffffffffffffbce6faada7179e84f3b9cac2fc632551
  ```

The signature shown in 6.2 is the one a signer that follows RFC 6979 gives for that identifier and that key. A signer that picks its one-time number at random gives a different signature each time, and each is as good.

### 6.5 Handing it in

```
curl -X POST -H "Content-Type: application/json" --data @transfer.json http://127.0.0.1:18081/transaction
```

| The node answers | Meaning |
|---|---|
| 201 and `{"status": "accepted", "tx_id": "TX_..."}` | The node has checked the transfer against the chain, is holding it for a block, and sends it once to the nodes it is connected to at that moment |
| 400 and `{"error": "..."}` | Refused, with the reason in words. Nothing was taken |
| 403 | This node is taking nothing from your machine's address for a few minutes. A program on the node's own machine is never refused this way |

Reasons you will meet:

- `coin ... does not exist or is already spent`: the coin has been spent, or the transfer that made it is not in a block yet.
- `coin ... holds X CVN, not the Y CVN the sender signed for`: `amount_units` is not the coin's `amount`. For a coin past its seven-year date the wording is `coin ... holds X CVN and Y CVN set aside for its owner, Z CVN in all, not the ...`.
- `transfer states a fee of X CVN but leaves Y CVN unaccounted for`: the fee is not inputs less outputs.
- `signature is not in its lower form`: see 6.4.
- `already known`: this node already holds this very transfer.
- `these coins are already being spent by a waiting transfer; to replace it, pay a higher fee than its X CVN`.
- `mempool is full; a transfer paying a higher fee than the lowest one waiting would be taken`: the node holds 5,000 waiting transfers. When that happens a transfer that pays nothing and spends coins less than a day old is the first to be turned away. Your change is always such a coin until a day has passed.
- `transaction is not valid JSON`: the body could not be read, or is larger than 256 KB, or lists more coins than any transfer can.

**Accepted is not paid.** Record the identifier before you send, then watch for the transfer in a block, the way you watch for deposits. Tell the customer it is sent when it is in a block, and treat it as final by the same rule as a deposit.

**A waiting transfer, and how to end one.** What happens to a transfer that is not mined depends on the node holding it.

- A node that mines drops a transfer that has waited two hours.
- **A node that does not mine, which yours is, does not drop it.** It keeps the transfer until it is in a block, or is replaced, or the node is restarted (waiting transfers are kept in memory only). All that time `/utxos` leaves its coins out, and handing the same transfer in again is answered `already known` and goes no further.
- A signed transfer never goes out of date. Anyone who holds a copy can hand it to a node for as long as every coin it spends is unspent.

So there is one sure way to end a transfer that has not been mined: **spend one of its coins in another transfer, and wait until that one is final.** To replace a waiting transfer on a node that holds it, the new one must spend at least one of the same coins and pay a higher fee than the old one; a transfer that paid nothing can be replaced only by one that pays something. Until the replacement is final, the first can still be mined in its place, on a branch your node has not seen. And never pay the same withdrawal a second time from *different* coins while the first could still be mined: both could be.

To send a waiting transfer round the network again, hand it to another node, or restart yours and hand it in afresh.

**Change cannot be spent until it is in a block.** A node spends only coins that are in its chain. After a transfer is accepted, the coins it spends are tied up and its change does not exist yet, until the next block. So:

- pay several withdrawals in one transfer. One transfer can make 50 coins: 49 payments and your change;
- keep your paying address's balance in a number of coins, not one, so that more than one transfer can be waiting at a time.

Asking for coins has limits of its own: `/utxos` answers 429 when one caller has asked too often (ten in quick succession, then one every two seconds), and 503 when the node is already making four such lists.

**Fees.** A transfer with no fee is valid, and by rule a fifth of every block can hold only transfers that pay none. How a miner fills a block is the miner's choice. The published miner takes paying transfers first, highest fee first, into four fifths of the block; then free transfers whose coins are all at least 1,920 blocks old (a day), longest waiting first; then free transfers of younger coins into whatever room is left. On a quiet chain everything goes into the next block. If you want a withdrawal ahead of the free ones on a busy chain, pay a small fee. The project's own pool pays 0.001 CVN on each of its payment transfers.

**Gathering deposits.** Coins at a customer's deposit address can only be spent with that address's key, and only in a transfer of their own. To move deposits to your paying address, send one transfer from each deposit address, spending up to 200 of its coins at a time. These need no fee: once the coins are a day old, such a transfer goes into the room that blocks keep for free transfers.

## 7. The seven-year rule, and reserves you do not touch

A coin that has not been spent for 4,905,600 blocks, about seven years, has a fifth of its amount set aside on it. The fifth is still its owner's: spending the coin, to anyone or back to the same address, spends the amount and the fifth together. If the coin stays unspent for seven more years, the fifth goes to a common vault that pays it out to miners over time, and a fifth of what remains is set aside in turn.

For an exchange this means one thing: **move every coin you hold at least once in seven years.** Sending it to your own address is enough and needs no fee. `sweep_at` in `/utxos` is the block at whose end the rule next touches a coin. Coins that come and go in the ordinary course of business are never near it.

Two details, so that nothing surprises you:

- After a coin's date, `/utxos` shows `held_units`, the part set aside, and `amount` goes on counting it. An address's balance counts it too. Nothing is lost while it is only set aside.
- A transfer must state a coin's `amount` exactly, so read `/utxos` when you build a transfer and not long before.
- A very small coin is treated differently. One of less than 12,500 units (0.000125 CVN) cannot lose a fifth and still be a coin, so at its date all of it is set aside, and seven years later all of it goes to the vault.

## 8. Amounts, and what to tell customers

- Show and take amounts with up to 8 decimals. Keep them as whole units; never as floating-point numbers. Read the node's JSON with a reader that keeps whole numbers whole: an amount above 90,071,992 CVN is more than a floating-point number holds exactly. In `/audit`, use `balance_units`; `balance` beside it is a floating-point figure for display.
- The smallest deposit that can reach you is 0.0001 CVN, because no smaller coin can be made. The smallest withdrawal you can pay is the same.
- Addresses are lower-case. There is no memo and no tag.
- A deposit is credited after 100 blocks, about 75 minutes, if you follow the project's advice.
- Total supply will be 486,727,500 CVN: 50 CVN a block for the first seven years, halving every seven years. What has been issued so far, and the other supply figures, are answered by the explorer at `/api/supply`.

## 9. Trying it

1. `python exchange_example.py selftest` checks each step of sections 3 and 6 against answers worked out by the node itself. Run your own code against the same figures: the address in section 3, and the text, identifier and signature in section 6.
2. On a test network, make an address, have coins sent to it or mine a block to it, and follow it through sections 4 to 6: see the deposit, wait for 100 blocks, pay a withdrawal, and see that arrive. (`build` says on the screen what the transfer spends, pays, returns and leaves as its fee, and writes the transfer itself to the file.)

   ```
   python exchange_example.py new-key paying.key
   curl "http://127.0.0.1:28081/utxos?address=CVN_..." > coins.json
   python exchange_example.py build --network devnet --key paying.key --coins coins.json --pay CVN_...=1.5 --fee 0.001 > transfer.json
   python exchange_example.py verify --network devnet transfer.json
   curl -X POST -H "Content-Type: application/json" --data @transfer.json http://127.0.0.1:28081/transaction
   ```

3. Ask in the project's Discord, linked from the [README](README.md), if anything in this guide does not match what the node does. That would be a fault in the guide or in the node, and either is worth a report.

`exchange_example.py` is an example, for learning the format and for the test networks. For real value, sign with the P-256 library your platform already trusts, following the same steps. The example's arithmetic is plain Python, which does not hide how long a calculation with a private key takes.

## 10. What is lacking, and what has not been tried

- **There is no signing program for unattended use.** The project's wallets need a person at the keyboard. The format is small and is given here in full, with an example that works, but an exchange has to do its own signing.
- **Nobody outside the project has followed this guide yet.** It was written from the code. The example was checked against the node's own answers for every address, signature and transfer in the project's answer key, and against the 17 transfers in the development network's chain. Two AI reviewers read the guide against the code and the example's arithmetic, and what they found is mended here; no person has reviewed either. A transfer built by the example has not been handed to a node, because the published test key holds no coins.
- **No exchange has integrated CVN.** Whatever a first integration finds will be put right here.
- **Every seed is run by one person today,** the project's maintainer. Section 2 says what that means for checking your node, and section 5 what it means for a node that has just started.
- **A node that does not mine keeps a waiting transfer until it is restarted** (section 6.5). That is how the program is today, not a rule of the chain.
- **The main network does not exist yet.** Its name, ports and first block will be published with its start.
- **The program has been written again in Rust,** to give the same answers as the Go program described here. If an answer ever differs, that is a fault in the Rust program. Since 11 December 2026 the development network is run by the Rust program alone, with three rules this one does not have; [its EXCHANGE_GUIDE.md](https://github.com/kalashnikovski/cvn_rust/blob/main/EXCHANGE_GUIDE.md) says which of this guide's calls it answers and what is different.
- **The explorer is not yet run publicly by the project.** Its source is public, and you can run your own.

## 11. Reporting a problem

For anything that could let someone take or create coins, report it privately first: on the repository's Security tab on GitHub, choose "Report a vulnerability". For everything else, open an issue on GitHub. The project sends no email.
