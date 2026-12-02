The CVN edition of XMRig, packaged for a rig system
====================================================

This package mines Covenant Standard (CVN) and nothing else. The standard
XMRig computes a different RandomX and cannot mine CVN.

The miner in it is the file "xmrig" from the release cvn-6.26.0-2 at

    https://github.com/kalashnikovski/cvn-xmrig/releases

and is not changed in any way. Its complete source is in that repository
under the same tag. It is XMRig with CVN's two RandomX settings and no
donation, under the GNU General Public License, version 3: see the file
LICENSE. All credit for the miner belongs to the XMRig developers.

The scripts around the miner, the script that built this package, and how
to use it on your rig system are at

    https://github.com/kalashnikovski/cvn_node/tree/main/deploy/rigs

Anyone can build this package again from there and compare it with this
one, byte for byte.
