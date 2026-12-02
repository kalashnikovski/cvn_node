# Mining CVN from a rig system

Many miners do not start mining programs by hand. They run a rig system, such as HiveOS or mmpOS, and tell it which miner to fetch and how to start it. This folder holds what those two systems need to run the CVN edition of XMRig, and the script that packs it.

**Status.** The packages are published with the miner's release `cvn-6.26.0-2`, and the addresses below work. The scripts are tested with a stand-in for the miner and were read against HiveOS's own scripts. Nobody has yet run them on a real rig. If you try one, please say what happened, on the project's [Discord server](https://discord.gg/7YZwyjnAvF) or in an issue.

## Before you start

- **CVN is mined on processors.** Graphics cards do not help.
- **You need a CVN address.** The wallet makes one; see the [Installation Guide](../../Installation_Guide.md).
- **You need somewhere to mine at.** A pool's name and port, or a CVN node of your own started with `--mining-listen 0.0.0.0`, which lets other machines on your network fetch work from it. The port is 18083 on the CVN Testnet and 28083 on the development network.
- **About 2.3 GB of free memory** on the rig, to mine at full speed.
- **Only this miner works.** The standard XMRig computes a different RandomX and cannot mine CVN.

## HiveOS

In a flight sheet, choose the miner **Custom** and open **Setup Miner Config**:

| Field | Value |
|---|---|
| Miner name | `xmrig_cvn`. HiveOS fills it in from the installation URL |
| Installation URL | `https://github.com/kalashnikovski/cvn-xmrig/releases/download/cvn-6.26.0-2/xmrig_cvn-6.26.0_2r1.tar.gz` |
| Hash algorithm | Leave it empty if HiveOS lets you, or choose `randomx`. It is a label in HiveOS; the miner does not use it |
| Wallet and worker template | `%WAL%.%WORKER_NAME%`, or `%WAL%` alone |
| Pool URL | The pool's name and port, for example `pool.example.org:18083` |
| Pass | `x`, or leave it empty |
| Extra config arguments | Empty, or options of XMRig set apart by spaces, for example `-t 8` to use eight threads. Not `-o`, `-u` or any option beginning `--http`: the pool, the wallet and the port come from the fields above |

The flight sheet's wallet is your CVN address. A worker's name after a dot is allowed: the pool pays the address and ignores the rest.

HiveOS takes the miner's name and version from the file name, so the installation URL must be the one above, unchanged.

A rig that has installed a package does not fetch another under the same file name. So a mended package always has a new name: the `r1` at the end becomes `r2`, and so on. To take a newer one, put its address in the flight sheet.

The miner's log is on its screen (`miner` on the rig) and in `/var/log/miner/xmrig_cvn/xmrig_cvn.log`. The options it was started with are in `/hive/miners/custom/xmrig_cvn/xmrig_cvn.conf`.

## mmpOS

Make a miner profile with the miner **custom**:

| Field | Value |
|---|---|
| Custom miner URL | `https://github.com/kalashnikovski/cvn-xmrig/releases/download/cvn-6.26.0-2/xmrig_cvn-6.26.0_2r1_mmpos.tar.gz` |
| Command line | `./mmp-launch.sh --pool pool.example.org:18083 --user YOUR_CVN_ADDRESS` |
| Platforms | the processor ones (`cpu_intel`, `cpu_amd`) |
| API port | as it is. If mmpOS passes none, or nought, the miner uses 60170 |

Options of XMRig may follow on the same line, for example `-t 8`. Not `-o`, `-u` or any option beginning `--http`.

mmpOS fetches an address once. A mended package has a new name, ending `r2` and so on, and so a new address to put in the profile.

Where mmpOS fills in a profile's pool and wallet, the command line can be written with its placeholders instead:

```
./mmp-launch.sh --pool %pool_server%:%pool_port% --user %user% --password %password% --api-port %api_port%
```

If the pool's or the wallet's placeholder is not filled in, the miner is not started and its log says which value is missing. Then write the value itself, as in the table. A password or a port that is not filled in falls back to `x` and to 60170.

## RaveOS

There is no package for RaveOS. Its help page says it does not support mining on processors, and its rules for a custom miner name only graphics cards. A CVN package there would have to take a graphics card's place and report the processor's speed under that card's name. If RaveOS adds processor mining, a package can follow.

## A Linux rig with no rig system

Unpack the miner's own Linux download from https://github.com/kalashnikovski/cvn-xmrig/releases and start it:

```bash
./xmrig -o pool.example.org:18083 -u YOUR_CVN_ADDRESS -a rx/0 --keepalive
```

## Checking a package

Each package holds the miner exactly as the project published it, and a few short scripts. Two ways to check one:

- Compare its SHA-256 sum with the file `SHA256SUMS_RIG_PACKAGES` in the same release: `sha256sum xmrig_cvn-6.26.0_2r1.tar.gz`. For revision `r1` that file reads:

  ```
  fa73b3f91dfd980ec84d983d6cfcbd40ec281d6298eb15b71df1656920a2f393  xmrig_cvn-6.26.0_2r1.tar.gz
  c374d5b33f7b5b6568886ed17690b0681f2b9abbee96e5abca1c74fc82aa4ad8  xmrig_cvn-6.26.0_2r1_mmpos.tar.gz
  ```

- Build it again and compare. On Linux, with this repository fetched: `bash deploy/rigs/build_rig_packages.sh`. It fetches the miner, checks its sum against the one written in the script, which it first holds to the one in [MINING_GUIDE.md](../../MINING_GUIDE.md), and packs. The result is the same, byte for byte, as the published package.

## What is here

| File | What it does |
|---|---|
| `hiveos/h-manifest.conf` | Tells HiveOS the miner's name, version, options file and log |
| `hiveos/h-config.sh` | Turns a flight sheet into the miner's options |
| `hiveos/h-run.sh` | Starts the miner with them |
| `hiveos/h-stats.sh` | Tells HiveOS the miner's speed and shares |
| `mmpos/mmp-external.conf` | Tells mmpOS the miner's name and version |
| `mmpos/mmp-launch.sh` | Starts the miner from a command line |
| `mmpos/mmp-stats.sh` | Tells mmpOS the miner's speed and shares |
| `PACKAGE_README.md` | Goes into each package: what it is and where its source is |
| `build_rig_packages.sh` | Fetches the miner, checks it, and packs both packages |
| `test_rig_packages.sh` | Tests all of the above with a stand-in for the miner |
| `testdata/` | Two answers written after the miner's own, for the tests |

The miner is always started with `-a rx/0 --donate-level 0 --keepalive`, and answers questions about its speed on the rig itself only (`127.0.0.1`, port 60170 unless mmpOS gives another).

The workflow `.github/workflows/rigs.yml` runs the tests and builds the packages twice on GitHub's machine, to show that two builds give the same bytes. It packs the miner and never starts it: nothing is mined there.

## Not checked

- **No real rig.** Neither package has been installed on HiveOS or mmpOS. A reviewer did read HiveOS's own scripts and the miner's source, and found that HiveOS calls each script the way it is written here and that the miner accepts every option and sends every field these scripts read.
- **The two speed scripts have never asked a running miner.** They are tested against an answer written from the miner's source code, which names the same fields HiveOS's own script for XMRig reads.
- **mmpOS.** Its FAQ gives the form of the speed report, and `mmp-stats.sh` follows it. How a package is laid out, the settings file and the placeholders are taken from packages other projects publish for mmpOS, not from mmpOS's own words.
- **HiveOS's "Hash algorithm" field.** Whether it may be left empty was not tried.
- **RaveOS.** Its help page could not be opened on the day this was written; what it says was read from a search result dated February 2025.
