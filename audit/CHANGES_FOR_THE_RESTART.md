# What changed for the restart of the development network

Written 26 November 2026 for the reviewers of the three rules below. Everything here is a claim by the authors. Where the code does not do what this says, that is a finding.

Three rules of the chain were changed together. None has a starting height: each holds from the first block of a new chain. No chain made under the earlier rules is valid under these, and no node may carry an earlier chain file or backup across the change.

## 1. Every fee is the miner's (change 3)

Before: while new coins were still being issued, a fifth of every transaction fee in a block went to the vault and four fifths to the block's miner.

Now: every fee in a block may be claimed by its miner, at every height. No part of a fee goes to the vault by rule. The setting for the share is gone from the code.

Unchanged: a block may pay its miner less than it is allowed (the new coins of its height, its fees, and the vault's payout for that height). Whatever it leaves unclaimed goes to the vault, so nothing issued is ever destroyed.

Where: `accountForBlock` in `node/vault.go`; the vault's new balance in `SaveBlockToStorageInternal` in `node/database_core.go`.

## 2. A fifth of every block is closed to transfers that pay a fee (change 8)

A transfer pays when its fee is more than nought. In any block:

- at most 400 transfers may pay (the limit of 500 transfers less a fifth of it), and
- the transfers that pay may measure at most 240,000 bytes together, by the rules' own measure of a transfer (the block limit of 300,000 bytes less a fifth of it).

Both must hold. The reward transaction is in neither figure. A block that breaks either is not valid. The rule never ends.

What it is for: a miner cannot fill the last fifth of a block with paying transfers, so leaving out transfers that pay nothing earns it nothing there. What it cannot do, and the documents say so: no rule can make a miner include a particular transfer; a sender and a miner who know each other can settle outside the fee; and with more than 400 paying transfers waiting and no free ones, the 401st waits although the block has room.

The program fills its own blocks from the same two figures (`paidTransferLimits`), so it cannot build a block the rule refuses.

Where: `paidTransferLimits`, `ValidateBlockTransactions` and `fillBlockFromCandidates` in `node/tx_rules.go`.

## 3. A swept fifth is kept on the coin for its owner for seven years (change 1A)

Before: a coin not spent for seven years lost a fifth of its amount to the vault at the end of the block where it reached that age, and its age was reset.

Now: every coin record can carry one more figure, what is set aside on it (`held` in the stored record, `HeldUnits` in the code, left out when nought). At the end of the block where a coin reaches its seven-year date:

- whatever was set aside on it at its last date, and has not been taken back, goes to the vault;
- a fifth of its amount, rounded down, is taken off the amount and set aside on the coin, unless that would leave less than the smallest coin allowed (what happens then was changed on 28 November 2026: see the section on the smallest coin below);
- its age becomes that block, so it is looked at again one interval later;
- as first built, a coin too small for a new fifth had none taken, and with nothing set aside was left exactly as it was. That is no longer so.

A coin is worth its amount and what is set aside on it together (`SpendUnits`). A transfer that spends it must state exactly that sum as the input's amount, and is given exactly that sum. The coins it makes have nothing set aside. So spending a coin, to anyone or to its own address, takes the fifth back, and a transfer signed for a coin before its second date is no longer valid after it.

At every block: the amounts of all coins, plus everything set aside on coins, plus the vault, equal exactly what has been issued.

The sweep happens at the end of the block, after the block's own transfers. A block that competes for the place of the newest block is judged against the coins as they were before the newest block, including before its sweep.

Where: `UTXORecord` in `node/blockchain_core.go`; `applySweep`, `undoSweep`, `sweepAmounts` and `nextSweepHeight` in `node/sweep.go`; `checkTransferAgainstCoins`, `lookupWithBlockUndone` and `undoBlockCoinChanges` in `node/tx_rules.go`; `SaveBlockToStorageInternal` and `RebuildStateBalanceCacheInternal` in `node/database_core.go`; `checkChainFile` in `node/backup.go`.

## Also changed, and not rules

- The wallets show what is set aside and until when, renew every coin with a fifth set aside, and send Renew and Combine with no fee unless the user asks to pay one (`node/renew.go`, `node/wallet.go`, `node/app.go`).
- The wallet notes each renewal it sends free and, if the coins are still unspent three days later, offers to send it again with a small fee (`node/renew_record.go`).
- When sending, a wallet user may give something to a second address in the same transfer: one more output, typed by the sender each time (`node/giving.go`).
- A pool pays an address owed less than 1 CVN whatever it is owed, from 0.002 CVN up, once it has gone twelve hours without a payment (`node/pool_payments.go`, `node/pool_pay.go`).

## After the first outside review of these changes (round 10)

- A damaged record of a sweep, or of the coins a block spent, now stops the rollback or the block that needs it. It used to be passed over (`node/sweep.go`, `node/tx_rules.go`).
- The quick check of a chain file (`checkChainFile` in `node/backup.go`) holds the vault after every block to that block and the vault before it.
- **Putting a backup back now works the chain out again.** `replayChainFile` in `node/backup_replay.go` starts an empty chain in a scratch file, gives it the backup's blocks one by one through the same two functions that take a block from another node (`ValidateBlockSignatures`, then `SaveBlockToStorageInternal`), and compares the result with the backup: every coin, the vault after every block, the total work through every block, and the records of what each block spent and swept. A record of spending or of a sweep that no block makes is refused. `--restore-backup` does this before anything is changed and holds the file it copies to the SHA-256 of the file it checked; `--check-backup-fully` does it by hand. The copy a node makes each day still gets the quick check only. There is no second copy of the rules: the replay borrows the node's one database handle (`GlobalBoltEngine`, `BlockchainFile`) for as long as it runs, which is why it can only run in a command and never inside a running node. That borrowing is the part most worth a reviewer's eye.

## After a security audit of the whole program (November 2026)

Five findings, none in a rule (`audit/out/fingings_securityaudit_codex.md`, not published). All five were real.

1. **Peer messages could exhaust a seed's memory.** Large messages (over 16 KiB) held at one time now share a fixed room, 16 MiB for strangers and 16 MiB for seeds, taken as the bytes arrive and given back when the message has been dealt with (`frameRoom`, `readFrameWithin`, `readLargePayload` in `node/gossip_mesh.go`; used in `serveInboundConnection` and in `node/relay_uplink.go`). A message that finds no room is taken off the connection and not kept; a connection with eight of those is closed. Answers that are always short are read to 64 KiB (`readSmallFrame`). Known limits: the room counts bytes as sent and the node holds several times that while decoding; a decoded block handed on for placing is not counted; whoever keeps the strangers' room full stops large blocks arriving from strangers, though not from seeds.
2. **A wallet read a node's answer without limit.** Every answer is read to a byte limit and a limit on list items (`decodeAnswerWithin` in `node/decode_limits.go`).
3. **The mining work port had no limits when no pool runs.** The pool's limits on connections and on answers without the work now hold for every miner that is not on the node's own machine, and an IPv6 address is counted by its first 64 bits (`handleStratumClient`, `minerAddressKey` in `node/stratum.go`).
4. **The seed's service ran as root.** `deploy/install_seed.sh` now runs it as a user of its own in a folder of its own, with the same limits as the pool's service, and moves an older seed's files across. Not run on a server yet.
5. **The update script could be made to delete a file outside its folder.** `deploy/update_seed.sh` accepts a plain file name only.

## After the second outside look at these changes (round 10 again, on `ce17a9a`)

The reviewer found no way to make or lose a coin with valid blocks, and no altered file that passes the full replay. It found four gaps in what a node does when its own chain file is damaged, and two in the seed scripts. None can be reached from the network.

1. **A record that is missing is damage, like one that cannot be read.** A node used to delete a record that was empty, so it could not tell "this block spent nothing" from "the record is gone".
   - The coins a block spent: the record is now held to the block every time it is used. It must list the coins the block's transfers name, all of them, in order, and no other (`spentRecordsOf` in `node/tx_rules.go`, used by `undoBlockCoinChanges` and `lookupWithBlockUndone`, and by the quick check of a chain file, `checkChainFile`, so the copy a node makes each day is held to it too). Nothing new is stored.
   - A block's sweep: every block now has a record, an empty list when its sweep touched no coin, and a missing one is an error (`storeSweepRecords`, `loadSweepRecords` in `node/sweep.go`). **This changes what a chain file holds.** A file written before it has no empty records and is refused; the restart already forbids carrying a chain file across.
   - The sweep also refuses to go on when the block one interval back is missing or cannot be read, or when a coin that is due cannot be read (`applySweep`). Both used to be passed over.
2. **A block that is missing or cannot be read stops a rollback.** It used to be deleted with its coins left in place. Now nothing is removed (`rollbackChainToHeightLocked` in `node/chain_work.go`). A block offered for a height whose stored block cannot be read was refused before too, but in silence, as a block already held; the node now says what is wrong (`SaveBlockToStorageInternal`).
3. **The full check never deletes the file it was given.** A file named like the check's own working file (`<chain file>.fullcheck-...`) is refused and left where it is (`replayChainFile`).
4. **The seed scripts.** `deploy/update_seed.sh` builds the new program before it stops the seeds, so a build that fails leaves them running. `deploy/install_seed.sh` finishes a move of an older seed's file that was cut off between its two steps. Neither has run on a server.

Known and left as they are, and believed at the time to be, all of them, a node standing still on its own damaged file and none a node going on with wrong coins (the next section shows a case this list missed): a coin that cannot be read is taken for no coin when a transfer is checked, so a sound block that spends it is refused as if the block were at fault (`bucketLookup`); a newest block that cannot be read is reported as the first block (`GetLatestBlockInternal`); a node whose rollback is refused tries the same switch again at every pass, with a line in the log each time; the total work is summed over the blocks that can be read (`sumChainWorkFromBlocks`).

Not changed: whoever keeps the strangers' room for large messages full stops large blocks arriving from strangers. It is the limit named above, and the reviewer's test of it shows the room refusing when it is full, which is what it is for.

What these do not do: a record that is present, fits its block and is wrong in what it says of a coin (its owner, its amount) is still believed by a running node. Only working the file out again from its blocks finds that, which is what putting a backup back does.

## After a third outside look, by another reviewer (on `1ff119f`)

It found no way to make or lose a coin with valid blocks, and could not break the fixes of the round before. It found one case in which a node with a damaged file did go on with wrong coins, which the section above said could not happen, and three smaller things. None can be reached from the network.

1. **The height a chain file records for its newest block is held to the blocks.** A node read a height that was missing or could not be read as "no blocks yet". It then started again from the first block with its old blocks and their coins still in the file, took rival blocks in their place one at a time, and let coins of the old blocks be spent. Now the height must be there, be a height, and be the last block the file holds (`storedTipHeight` in `node/database_core.go`). A file that fails this is not opened (`InitBoltEngine`). A block is stored only on top of the newest block or in its place (`SaveBlockToStorageInternal`). A rollback is refused (`rollbackChainToHeightLocked`). The newest block must itself be readable. And a file that holds coins or a height and no blocks at all is not taken for a new file, which it used to be: it was given a first block and its old coins stayed spendable.
2. **The first block is held to this network's first block in every part.** The checks looked at its identifier only, and the identifier is a field of the stored block. A file whose first block bore the right identifier and another date passed the full check, was put back, and the node then refused the second block every other node takes. Now the quick check requires the first block to be what its identifier says (`checkChainFile`), the full check requires it to be this network's first block in every part (`compareFileWithItsBlocks`), and a node refuses to start on a file where it is missing, unreadable or different (`checkStoredGenesis`).
3. **An amount that is not written as an amount is not passed over.** Such an amount is read without an error, as an amount that is not valid. The sweep took that for a coin too small to sweep. It now stops the block (`applySweep`), and the quick check of a chain file refuses the coin. The same is asked of every coin kept in a record of spent coins or of a sweep before the record is used (`coinRecordSound` in `loadUndoRecords` and `loadSweepRecords`): a rollback used to write such a coin back with an amount of nought.
4. **The seed scripts** (not run on a server). `deploy/update_seed.sh` makes the new program runnable by the seed's user whatever the server gives new files by default. `deploy/install_seed.sh` never deletes a copy left by a run that was cut off: it sets it aside and says so, because after a reboot in between that copy can be the whole chain. It no longer writes through a link put in the seed's folder.

Left as it is, on purpose: a backup can carry the note that its node's download has not yet been vouched for by a node that is not a seed, and while that note stands the limit on deep changes of chain does not hold for the blocks above it. The full check does not look at the note, so a file can be made to carry it when it should not. With the note a node is as open as one that has just joined, which is the safe side. Taking it away from a backup that rightly has it could hold a node for ever to a chain that only a seed vouched for. The reason is written at the top of `node/backup_replay.go`.

The reviewer's tests of the sync pass when a rollback is refused, of a newest block that cannot be read, and of the full check over a chain with a rollback, a sweep and the end of emission are taken into the suite (`node/damaged_file_test.go`).

## After the same reviewer's second look (on `371e0c2`)

It confirmed its four earlier findings closed, found nothing wrong with the reason given for the note that is kept, and found three more things. Two of them are again a node going on wrongly after damage to its own file. The second was on the authors' own list of things believed harmless.

1. **A node holds its coins to what has been issued, when it starts.** A file whose coins did not belong to its blocks started normally: blocks cut off the end with their coins left behind, or a coin put in by hand. The coin could then be spent. Now a node adds up every coin, with what is set aside on coins and the vault after its newest block, and the sum must be exactly what has been issued through that block (`storedCoinsAddUp` in `node/database_core.go`, with `coinsHeldAgainstIssued` in `node/backup.go`, the same sum the check of a chain file uses). If it is not, the node does not start. **What this does not find:** a coin given to another address with the totals left alone. Only working the file out again from its blocks finds that, which is done when a backup is put back and is too slow to do at every start.
2. **The total work of a chain is never summed over a hole.** Where the total was not recorded, it was added up from the blocks, and a block that was missing or could not be read was passed over. The node's own total then came out too low, and it left its chain for a branch that proved less work. Now the sum fails on such a block (`sumChainWorkFromBlocks` in `node/chain_work.go`). A block whose total cannot be worked out is not stored (`storeChainWork`), a node does not start if it cannot rebuild its totals (`EnsureChainWorkIndex`), and the sync pass keeps its chain when it cannot say how much work that chain holds (`chainWorkThroughChecked`).
3. **The check of a chain file reads the height as a node does.** A height not written in a node's own form passed both checks and the restore, and the node then refused to start on the restored file. The check now refuses it (`checkChainFile`).

Still left, of the list given two sections above: a coin that cannot be read at all is taken for no coin when a transfer is checked, and a refused rollback is tried again at every pass. Twice now an item on that list has turned out to be worse than the authors believed, so the list is no assurance. What can be said is narrower: a node now refuses to start on a file whose height, newest block, first block, coin totals or total work it cannot trust, and refuses the blocks, rollbacks and switches of chain that need a record it cannot read.

## After the restart: the smallest coin is set aside whole, and then taken (28 November 2026)

This is a fourth change of rule, made after the network was started afresh under the three above. It changes one thing in rule 3: what a sweep does with a coin too small to lose a fifth.

Before: a coin whose amount, less a fifth, would be under the smallest coin allowed (10,000 units, 0.0001 CVN) had no fifth taken. With nothing set aside on it, it was not touched and never looked at again. A coin whose key is lost therefore came to rest at between 10,000 and 12,499 units and stayed in every node's coin set for ever, and a coin made that small stayed from the start.

Now, at the end of the block where a coin reaches its date:

- whatever was set aside on it at its last date goes to the vault, as before;
- if its amount, less a fifth rounded down, is at least the smallest coin allowed, the fifth is set aside, as before;
- otherwise **all of its amount is set aside**: the record becomes an amount of nought with the whole amount set aside, and its age becomes that block. It is still its owner's. Spending it gives all of it, by the spending rule as it already was (an input states the amount and what is set aside together);
- a coin whose amount is nought had all of it set aside one date ago. What is set aside goes to the vault, nothing is left, and **the record is deleted from the coin set**. The sweep's record of that block holds the coin as it was, marked as not kept (`Kept: false`), which puts it back if the block is removed and keeps a later sweep from looking for it.

A fifth that rounds down to nothing counts as a coin that cannot lose a fifth, and is set aside whole too; with a smallest coin of 10,000 units that cannot arise, and the rule does not lean on it.

Every coin is therefore due at its date; none is passed over. The sweep's record of a block marks each coin it touched as kept or not. A record whose mark does not agree with the coin beside it (not kept, with an amount; or kept, with an amount of nought) is refused as damage wherever it is read, because a coin wrongly marked as not kept would never be looked at again on that node while every sum stayed right. A coin worth nothing (no amount, nothing set aside) cannot arise, and a record of one that is due stops the block as damage. The record of the first block's output, which pays nothing, is never due and is not touched.

What does not change: the spending rule, the vault's sum, what is hashed or signed, and any message between nodes. The amounts of all coins, plus everything set aside on coins, plus the vault, still equal exactly what has been issued, at every block.

Old and new programs: the two agree on every block until a coin too small to lose a fifth reaches its date. On a network whose interval is seven years that cannot happen in the network's first seven years. From that block on they hold different coins, though neither refuses the other's blocks at once: the block of the date itself, and the block one interval later, are accepted by both, and the two part at the first block after that which spends a coin the new program has taken, or whose payout from the vault is more than the old program allows. A node that ran the old program past such a date and then changes to the new one on the same database passes every check at start and is still wrong: the small coins the old program passed over are never looked at again on that node. So the new program must be in place before the first such date, or the database made afresh. A coin that already had something set aside when the old program reached its date is not passed over on such a node: the old program recorded it as kept, so the new one finds it, but one interval later than a node that ran the new program throughout, and the two nodes still hold different coins. What a node tells an owner differs sooner than any block does: from the day a coin of under 12,499 units exists, the new program gives it a date and the old one gives it none, and a node that changed program late shows such a coin with a date already past. The exception is a development network started with a shortened interval (`CVN_DEVNET_SWEEP_BLOCKS`): there small coins reach their dates within minutes, the two programs differ at once, and its database must be made afresh. The public development network does not set it. The authors rely on this to bring the change to the development network without starting it afresh, and it must be in every program before any public network starts.

Where: `sweepAmounts`, `applySweep`, `loadSweepRecords` and `nextSweepHeight` in `node/sweep.go`. Not rules, and changed with it: the text wallet's line about the oldest coin (`describeCoinDates` in `node/wallet.go`) says all of a small coin is set aside, and says both when a small coin and a larger one share the earliest date; `ListSpendableCoins` in `node/tx_rules.go` and `poolCoinUsable` in `node/pool_pay.go` asked for an amount of at least one unit and would not have shown such a coin to its owner; they now ask what spending the coin gives.

Tests: `node/small_coin_sweep_test.go` (a coin set aside whole and then taken; a coin that loses one fifth first; an owner who comes back between the dates and in the block of the second; the block that took a coin removed and put back, and a rival of it; a copy of the chain passing both checks; a record worth nothing). `TestTheSweepOnCoinsWrittenByHand` and `FuzzAFifthIsSetAsideOrTheWholeCoin` in `node/held_fifth_test.go`. `TestCoinsAreNeverCreatedOrLost` now pays small coins to an address with no key and works out, from the coins themselves, which must be set aside whole and which must be gone. `TestThePoolAndACoinWithAFifthSetAside` holds that a pool still pays from a coin of its own that was set aside whole. Ten faults were then put into the changed code one at a time (a coin with nothing left kept as a record, a taken coin marked as kept, a small coin taken at its first date, the old rule, a taken coin not put back when its block is removed, a wrong date told to the wallet, a coin hidden from the wallet or from the pool, what is taken not reaching the vault, a coin set aside whole keeping its old date). Each made at least one of these tests fail; two did so only after a check was added for them. Four reviewers of the authors' own then read the change. They found no coin created, lost or taken. From what they did find: `sweepAmounts` sets aside whole a coin whose fifth rounds down to nothing, `loadSweepRecords` holds the mark of kept to the coin, the text wallet's line was corrected, and `node/small_coin_review_test.go` holds the tests they showed to be missing: a block that spent a coin set aside whole removed and put back, alone and together with the block of the sweep, and a copy of that chain; real rival blocks at a small coin's second date; four coins of one transfer that meet different ends in one block; a record whose mark of kept is wrong; a transfer left waiting for a coin the sweep then takes; the pool and a record with less than nothing set aside; what the wallet says of a small coin. Seven more faults were put in for these (the mark not held to the coin, a rival block not shown a coin that was taken, coins recorded after a taken one not looked at again, the record of spent coins refusing an amount of nought, and others), and all seventeen made a test fail.

The first outside review (Gemini, 28 November, of `d00b150`; its report is `audit/out/findings11_gemini4hydrogen.md`) ran the suite and the tests with real nodes, and found no coin created, lost or taken and no block on which two nodes differ. It found one fault, in the wallet and not in a rule: coins made by one transfer share a date, and when a small coin and a larger one were the oldest together, the text wallet's line spoke only of the one it was given first, so an owner could be told "a fifth" of a date at which all of a small coin is set aside. The line now says both. It also named four claims of this section that no test held, and showed each to be true with a test of its own; `node/small_coin_outside_review_test.go` now holds the project's tests for them: a sweep's record that says a taken coin was kept, or holds a coin worth nothing; a coin of a few units, whose fifth rounds down to nothing, through the whole sweep on a chain; a record as the older program wrote it, read by this one, and its coin found again one interval later; and a coin set aside whole seen through the node's web answers and renewed by its owner. What it said of the two programs after a small coin's date is written above.

Gemini then read the fix, `5c5a47c` (its report is `audit/out/findings11b_gemini4hydrogen.md`), and reported no finding. Its own proof passes against the new line. It put one fault into the program for each of the six tests and each test failed. It found each sentence added here true of both programs, and named three details left out, which are now in the paragraph on old and new programs. It also named checks its own tests had made and ours had not. Those are added to `node/small_coin_outside_review_test.go`: a renewal with no fee, and the putting back of the removed block, for a coin of a few units; the check a node makes at start, on the coins as the older program left them; and a coin set aside whole sent to another address with no fee, refused a fee alone, and spent together with a larger coin and a fee. Two things it noted are left as they are. Of several coins of one kind that share the earliest date, the text wallet still says "Oldest coin" and "it". And the explorer page gives one date, the earliest, for everything set aside on an address's coins: for a coin whose date is later that is early, and never late.

Known and left: the window wallet's explanation still says "a fifth" without the case of the smallest coin. A transfer of one small coin alone, with a fee, cannot be built, because nothing would be left for a coin; a renewal with no fee can, and so can a transfer that spends it with other coins. That was already so. What is new is that the wallet counts small coins among those to renew, so a renewal for which a fee is named stops at a group made only of such coins and says why; with no fee, which is how a renewal is sent unless its owner chooses otherwise, it goes through. In the sweep, a coin that is due but whose recorded age is not the block that made it or last swept it is still passed over (`coin.Age != bornAt`); the authors believe no sound database can hold one, and have not changed it.

## What the authors tested

For each rule, tests were written before the code and shown to fail without it. `TestCoinsAreNeverCreatedOrLost` runs a small economy through transfers, fees, sweeps, fifths set aside, taken back and expired, vault payouts, under-claimed blocks, the end of emission and rollbacks, and after every block checks that nothing was created or lost, that the sweep touched exactly the coins that were due, and that every other coin is unchanged. Faults were planted in the rules one at a time and the tests caught each. Real nodes on one machine were run through full blocks under rule 2 and through both sweep dates under rule 3.

All of that was done by the same people who wrote the code. None of it is a reason to believe the rules are right.
