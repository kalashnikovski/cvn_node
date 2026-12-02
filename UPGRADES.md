# How a change to the rules is announced

A rule of the chain decides which blocks and transfers are valid. If such a rule changes, every miner, pool, exchange and node has to change programs before it takes effect, or be left behind. This page says how much warning they get, where it is given, and what each of them should do.

**Status.** CVN has not launched. No rule has ever been changed on a public CVN network, so this procedure has not been used. On the development network every rule change so far has meant starting the network afresh.

## 1. What cannot happen

- **Nobody can change a rule for you.** There is no key, vote or authority that changes the rules of a running node. A rule changes only when the people running nodes install a program that has the new rule.
- **No change without a program.** A rule changes only at a block height written into a published release, with the change described in plain words. Nothing is switched on from outside.
- **No change by surprise.** The height is announced as this page says, before it is reached.

A node that is not updated keeps the old rules. That is every node's right. It also means the node parts from the others at the height of the change; section 5 says what follows.

## 2. How much warning

The warning runs from the day the release that carries the change is published, with its programs and their sums, to the height at which the change takes effect. It is counted in blocks. The days are what those blocks come to at one block every 45 seconds.

| Network | Least warning | In blocks |
|---|---|---|
| Main network | 30 days | 57,600 |
| CVN Testnet | 7 days | 13,440 |
| Development network | none promised | |

The development network exists to try things. It may be changed or started afresh at any time.

The CVN Testnet may also be started afresh in place of a change at a height. That too is announced at least 7 days ahead. Its coins have no value, so nothing is lost.

A main network is never started afresh.

**An urgent repair.** A fault that puts coins or the chain at risk while it stays open may not allow 30 days. Then the warning is as long as the fault allows, the notice says plainly that it is shorter than this page promises and why, and a full account of the fault is published once the repair is in place. This is the only exception.

## 3. Where it is announced

All of these, on the same day:

- the release itself, at https://github.com/kalashnikovski/cvn_node/releases. A release that changes a rule says so in the first lines of its notes;
- the site, https://covenantstandard.online;
- [@CVNStandard on X](https://x.com/CVNStandard);
- the project's [Discord server](https://discord.gg/7YZwyjnAvF).

Pools, exchanges and seed hosts that have asked to be told are also told directly, where they said to reach them. The project sends no email.

A reminder is posted about a week before the height, and again about a day before.

## 4. What a notice says

Every notice of a rule change gives:

1. what changes, in plain words, and why;
2. the height, and the date and hour it is expected, with the caution that the height decides and the date is an estimate;
3. the release to install, where to get it, and the SHA-256 sums of its programs;
4. what happens to a node that is not updated;
5. what a miner, a pool, an exchange and a seed host each have to do;
6. whether anything changes for coins already held or for wallets.

A notice, as it would be written:

```
RULE CHANGE on the CVN Testnet at block 250,000

What changes: [one or two plain sentences].
Why: [one or two plain sentences].

When: at block 250,000, expected about 14 March, 09:00 UTC. The block
height decides. The date is an estimate and will move a little.

What to do: install release v5.1.0 before then.
  https://github.com/kalashnikovski/cvn_node/releases/tag/v5.1.0
  The SHA-256 sums of its programs are in the release.

If you do not update: your node keeps the old rule. From block 250,000
it no longer follows the same chain as nodes that updated.

Miners: update and start as usual. Nothing else changes.
Pools: update the pool's node before the height.
Exchanges: update before the height. Stop deposits and withdrawals 100
blocks before it, and open them again 100 blocks after it.
Seed hosts: update before the height.

Coins and wallets: [nothing changes / what changes].
```

The release and the height in it are made up, to show the form.

## 5. If a node is not updated in time

The old program keeps the old rule. From the height on, it and the updated nodes no longer agree about which blocks are valid. The old node either stops receiving blocks it accepts, or follows a chain made only by others who did not update.

Coins held before the height are the same coins on the updated chain. Updating late does not lose them.

What to do: install the release and start the program. If the node had gone on for more than 100 blocks under the old rule, it will not give those blocks up by itself, because a node does not replace more than 100 of its own blocks. Then stop it, delete its chain file, and start it again: it downloads the chain afresh. Your wallet is not in that file.

What a late miner does lose is the blocks it mined after the height under the old rule. They are not part of the updated chain.

## 6. What each should do

- **Miners.** Update when the release is published. There is no reason to wait for the height: the release follows the old rule until then.
- **Pools.** Update the pool's node well before the height, and tell your miners when you have. A miner at a pool needs no update for a rule change unless the notice says so.
- **Exchanges.** Update before the height. Stop deposits and withdrawals 100 blocks before it, and open them again once your node has passed it by 100 blocks. See [EXCHANGE_GUIDE.md](EXCHANGE_GUIDE.md).
- **Seed hosts.** Update before the height, always. A seed on the old rule would send new nodes the wrong way. See [SEED_HOSTS.md](SEED_HOSTS.md).

## 7. Releases that change no rule

Most releases change no rule. They mend faults, add features or improve speed. They need no warning and no height: install them when it suits you. A release that does change a rule says so in the first lines of its notes; one that says nothing of the kind changes none.

## 8. What the program does not do yet

These would make a rule change safer, and none of them is built:

- **The program does not tell you a newer release exists.** A node does not say which release it runs, and does not learn what others run.
- **No countdown.** A release that carries a rule change does not yet print how many blocks remain until its height.
- **A node left behind is not told why.** It sees that blocks stopped coming, or that seeds disagree with it, and does not say that the likely cause is a missed update.

Until they are built, the places in section 3 are the only way to learn of a change. Follow at least one of them.

## Not checked

- This procedure has never been used. The first rule change on the CVN Testnet will be its first trial.
- The figures (30 days, 7 days, 100 blocks around the height for exchanges) are first settings. They may change before the main network, and this page will say so if they do.
- How a node of an older release behaves at the height of a change, and how it comes back after a late update, have not been tried on a network, because no public network has had a rule change.
