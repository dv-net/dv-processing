package ton

import (
	"crypto/ed25519"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	testMnemonic12  = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"
	testMnemonic24  = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon art"
	testMnemonic24b = "void come effort suffer camp survey warrior heavy shoot primary clutch crush open amazing screen patrol group space point ten exist slush involve unfold"
)

// Golden vectors generated with the official JS SDK (@ton/ton 15.4.0, @ton/crypto 3.3.0):
//
//	priv := deriveEd25519Path(bip39Seed(mnemonic, passphrase), [44, 607, sequence])
//	WalletContractV5R1.create({ workchain: 0, publicKey })                                 // mainnet
//	WalletContractV5R1.create({ workchain: 0, publicKey, walletId: { networkGlobalId: -3 } }) // testnet
//
// testMnemonic12/sequence 0 matches what Tonkeeper and OKX show after importing the mnemonic.
// Both 24-word mnemonics are not valid TON-native mnemonics, so wallets import them as BIP39.
var walletVectors = []struct {
	mnemonic   string
	passphrase string
	sequence   uint32
	priv       string
	pub        string
	mainnet    string // non-bounceable
	mainnetB   string // bounceable
	raw        string
	testnet    string // non-bounceable, test-only
}{
	{
		mnemonic: testMnemonic12,
		sequence: 0,
		priv:     "b477ef5ed17fb8a2b8faddd7a9835a227243a82c70b190c7af4896155aa7df9f",
		pub:      "7952e94118f34607c75e23258dd9220d66ccac5a3ee074125c25068e8107bfbf",
		mainnet:  "UQBHyu-oZVDHRYQ1-rKlGqpHy5yAqanPBirEQNMNOmfHLtaT",
		mainnetB: "EQBHyu-oZVDHRYQ1-rKlGqpHy5yAqanPBirEQNMNOmfHLotW",
		raw:      "0:47caefa86550c7458435fab2a51aaa47cb9c80a9a9cf062ac440d30d3a67c72e",
		testnet:  "0QCf9EYCGEnzNflKo0BRm4IM0g2i094C_uqgJBSBmHZMUG87",
	},
	{
		mnemonic: testMnemonic12,
		sequence: 1,
		priv:     "ee7d43cd863e47480496a7ab9e8ff8daaa220cb90d21747800b3e07fdf49152e",
		pub:      "1d87da6f9190dddea5650e9156ff32ca359e61fb473642f0c76b7b79514f0d4d",
		mainnet:  "UQAockb65N9NqreZHrYfhipG94Q_gZYTBkV0mvaopLEEzOgi",
		mainnetB: "EQAockb65N9NqreZHrYfhipG94Q_gZYTBkV0mvaopLEEzLXn",
		raw:      "0:287246fae4df4daab7991eb61f862a46f7843f8196130645749af6a8a4b104cc",
		testnet:  "0QCNPKI57deSd6mi4EpSfBHIofQQJYZw3FvUgDKl50fOsxMp",
	},
	{
		mnemonic: testMnemonic12,
		sequence: 42,
		priv:     "18215618f8f2b9016eaeb956e8be807369c64e657c231d53e2ca97dde3d90d4f",
		pub:      "30308830266dfbe034291a823ea16a5459b476e089d9c4f81b8d0ddcf5d5f7a8",
		mainnet:  "UQBhp6gO_LQr3IvbtSf_zpIM2TPHLNJC2JTINkdrGgI-WrgM",
		mainnetB: "EQBhp6gO_LQr3IvbtSf_zpIM2TPHLNJC2JTINkdrGgI-WuXJ",
		raw:      "0:61a7a80efcb42bdc8bdbb527ffce920cd933c72cd242d894c836476b1a023e5a",
		testnet:  "0QCXm-BHEbQnrRcGVOZhxqfgSmLlm9kmzLtnD1QNbI9wNVfZ",
	},
	{
		mnemonic:   testMnemonic12,
		passphrase: "TREZOR",
		sequence:   0,
		priv:       "d0f0c5522593343e960933db00c1df873c0c1f87771c853c2bf0ef23b2f97b41",
		pub:        "3a2da797ef192099b8d918e55e5e2c54ea228637fdec66d77264ac22e447db4a",
		mainnet:    "UQBL9EHEd5TsCF64mP6CVW0W6BGzR0D-aAFMOdVE9RgwQ83R",
		mainnetB:   "EQBL9EHEd5TsCF64mP6CVW0W6BGzR0D-aAFMOdVE9RgwQ5AU",
		raw:        "0:4bf441c47794ec085eb898fe82556d16e811b34740fe68014c39d544f5183043",
		testnet:    "0QADZhpztO51FeE6nxI06ClLo2PGMG0KhwHkKTq2zWTd7oqX",
	},
	{
		mnemonic: testMnemonic24,
		sequence: 0,
		priv:     "618373f1049ac823d23c406ac4155bef631d6b095b18f974abc4065c0bf7b96b",
		pub:      "c6d2c947e552974c9f739fd7a02652519b8eef8cb9eef7867ac2e8f85777f244",
		mainnet:  "UQC020bHeiUqqyw8BB4EttblmRidKkT_hnINJ-8rZCP0L1Dw",
		mainnetB: "EQC020bHeiUqqyw8BB4EttblmRidKkT_hnINJ-8rZCP0Lw01",
		raw:      "0:b4db46c77a252aab2c3c041e04b6d6e599189d2a44ff86720d27ef2b6423f42f",
		testnet:  "0QDMSAmRLcSMWXLxRBud0nfiP0ORYlKOfNZe2sZC0HSnTL0u",
	},
	{
		mnemonic: testMnemonic24,
		sequence: 1,
		priv:     "f8073758b629a31eaad63f81adb1fae986860889ee02bc04edf8de963a8753fd",
		pub:      "ee05097e317756c05030181035a4e9feca2a6eea2b9eb7d08e6f9fb9d4f005eb",
		mainnet:  "UQBF5e73EENxa7aUNeAU4owyNxyIH7ssJR9z-8qwisaXwJks",
		mainnetB: "EQBF5e73EENxa7aUNeAU4owyNxyIH7ssJR9z-8qwisaXwMTp",
		raw:      "0:45e5eef71043716bb69435e014e28c32371c881fbb2c251f73fbcab08ac697c0",
		testnet:  "0QADNLwbs5pi9N8YTAw_Ogat9JdPGbZUcCV31ECFa7-otLUn",
	},
	{
		mnemonic: testMnemonic24b,
		sequence: 0,
		priv:     "321044a4e2ef3a679cbba048fe1c336b398ace39b0ca5e3f4dfc361e3826915b",
		pub:      "453db3e5a98e9cd87cc3a3e9586fb9bccbaac3df85b37dbfb359e0e5d0e5f2d8",
		mainnet:  "UQAV_YaDn9YGvaHqeS8gvW1mbvNG8vPmdNyAXvTPj-Fqn2j5",
		mainnetB: "EQAV_YaDn9YGvaHqeS8gvW1mbvNG8vPmdNyAXvTPj-FqnzU8",
		raw:      "0:15fd86839fd606bda1ea792f20bd6d666ef346f2f3e674dc805ef4cf8fe16a9f",
		testnet:  "0QD2gRCNgH0uF2kCbc0A0NpjtQm62dLwSeTgGvxYPyLDDEWz",
	},
	{
		mnemonic:   testMnemonic24b,
		passphrase: "TREZOR",
		sequence:   7,
		priv:       "134a87391c90be724c85ca783e1d175903ff087ae8afb4f237412af75fd489a0",
		pub:        "c62f89b82308c1f0fe63c86e7f08e927f507cbf4a937b169865da482080170b6",
		mainnet:    "UQAnXxrbxyaXW3sGPAtUtNUgNMK2kQvsQKxLnPrani98SwUT",
		mainnetB:   "EQAnXxrbxyaXW3sGPAtUtNUgNMK2kQvsQKxLnPrani98S1jW",
		raw:        "0:275f1adbc726975b7b063c0b54b4d52034c2b6910bec40ac4b9cfada9e2f7c4b",
		testnet:    "0QC4J10Yz07rsF-FlchIh2_mVG-jGvAm_tDT3PW9930UwFnC",
	},
}

func TestSLIP10Ed25519SpecVector(t *testing.T) {
	// SLIP-0010, test vector 1 for ed25519
	seed, _ := hex.DecodeString("000102030405060708090a0b0c0d0e0f")

	master, err := deriveEd25519(seed, nil)
	require.NoError(t, err)
	require.Equal(t, "2b4be7f19ee27bbf30c667b642d5f4aa69fd169872f8fc3059c08ebae2eb19e7", hex.EncodeToString(master.Seed()))

	key, err := deriveEd25519(seed, []uint32{0, 1, 2, 2, 1000000000})
	require.NoError(t, err)
	require.Equal(t, "8f94d394a8e8fd6b1bc2f3f49f5c47e385281d5c17e65324b0f62483e37e8793", hex.EncodeToString(key.Seed()))

	_, err = deriveEd25519(seed, []uint32{hardenedOffset})
	require.Error(t, err)
}

// TestPrintWallets prints the keys and addresses derived from the test mnemonics.
// Run: go test ./pkg/walletsdk/ton/ -run TestPrintWallets -v
func TestPrintWallets(t *testing.T) {
	for _, testnet := range []bool{false, true} {
		sdk := NewWalletSDK(testnet)

		for _, v := range walletVectors {
			priv, addr, err := sdk.GenerateKey(v.mnemonic, v.passphrase, v.sequence)
			require.NoError(t, err)

			t.Logf("words=%d testnet=%v passphrase=%q sequence=%d\n"+
				"  private key: %s\n"+
				"  public key:  %s\n"+
				"  address:     %s\n"+
				"  bounceable:  %s\n"+
				"  raw:         %s",
				len(strings.Fields(v.mnemonic)), testnet, v.passphrase, v.sequence,
				hex.EncodeToString(priv.Seed()),
				hex.EncodeToString(priv.Public().(ed25519.PublicKey)),
				addr.String(),
				Address{Workchain: addr.Workchain, Hash: addr.Hash, Bounceable: true, TestOnly: addr.TestOnly}.String(),
				addr.RawString(),
			)
		}
	}
}

func TestWalletMainnet(t *testing.T) {
	sdk := NewWalletSDK(false)

	for _, v := range walletVectors {
		addr, err := sdk.AddressWallet(v.mnemonic, v.passphrase, v.sequence)
		require.NoError(t, err)
		require.Equal(t, v.mainnet, addr)

		// any string form of the same account resolves to the same key
		for _, form := range []string{v.mainnet, v.mainnetB, v.raw} {
			secret, err := sdk.AddressSecret(form, v.mnemonic, v.passphrase, v.sequence)
			require.NoError(t, err)
			require.Equal(t, v.priv, secret)

			public, err := sdk.AddressPublic(form, v.mnemonic, v.passphrase, v.sequence)
			require.NoError(t, err)
			require.Equal(t, v.pub, public)
		}

		parsed, err := ParseAddress(v.mainnet)
		require.NoError(t, err)
		require.Equal(t, v.raw, parsed.RawString())
		parsed.Bounceable = true
		require.Equal(t, v.mainnetB, parsed.String())
	}
}

func TestWalletTestnet(t *testing.T) {
	sdk := NewWalletSDK(true)

	for _, v := range walletVectors {
		addr, err := sdk.AddressWallet(v.mnemonic, v.passphrase, v.sequence)
		require.NoError(t, err)
		require.Equal(t, v.testnet, addr)

		secret, err := sdk.AddressSecret(v.testnet, v.mnemonic, v.passphrase, v.sequence)
		require.NoError(t, err)
		require.Equal(t, v.priv, secret)
	}
}

func TestAddressMismatch(t *testing.T) {
	sdk := NewWalletSDK(false)

	_, err := sdk.AddressSecret(walletVectors[1].mainnet, testMnemonic12, "", 0)
	require.ErrorIs(t, err, ErrAddressMismatch)

	// same account index, different mnemonic length
	_, err = sdk.AddressSecret(walletVectors[0].mainnet, testMnemonic24, "", 0)
	require.ErrorIs(t, err, ErrAddressMismatch)

	_, err = sdk.AddressPublic("garbage", testMnemonic12, "", 0)
	require.ErrorIs(t, err, ErrInvalidAddress)
}

func TestInvalidMnemonic(t *testing.T) {
	sdk := NewWalletSDK(false)

	for _, mnemonic := range []string{
		"",
		"abandon abandon abandon",
		// bad checksum: last word of a valid 24-word mnemonic replaced
		strings.Replace(testMnemonic24, " art", " abandon", 1),
		// unknown word
		strings.Replace(testMnemonic24b, "void", "voidd", 1),
	} {
		_, err := sdk.AddressWallet(mnemonic, "", 0)
		require.ErrorIs(t, err, ErrInvalidMnemonic, mnemonic)
	}
}

func TestValidateAddress(t *testing.T) {
	v := walletVectors[0]
	mainnet, testnet := NewWalletSDK(false), NewWalletSDK(true)

	for _, addr := range []string{v.mainnet, v.mainnetB, v.raw} {
		require.True(t, ValidateAddress(addr), addr)
		require.True(t, mainnet.ValidateAddress(addr), addr)
	}

	// standard base64 alphabet is accepted as well
	require.True(t, ValidateAddress("UQAM0Qg8PwIWZOkJAFJ6kZOPFnogDerRFOpPLSUdGnWGU2EP"))
	require.True(t, ValidateAddress("UQC59E93PzLSrNP7AEJhR+Ufi98b/Q0ElT94TfcdOJEqPkym"))

	// network flag must match the SDK network
	require.False(t, mainnet.ValidateAddress(v.testnet))
	require.True(t, testnet.ValidateAddress(v.testnet))
	require.False(t, testnet.ValidateAddress(v.mainnet))
	require.True(t, testnet.ValidateAddress(v.raw))

	for _, addr := range []string{
		"",
		"UQDirP22rbgIZLzppawr2lJt42Xf3P9uJJtnbK-CnlqgiQFM",                   // bad crc
		"UQDirP22rbgIZLzppawr2lJt42Xf3P9uJJtnbK-CnlqgiQF",                    // short
		"0:e2acfdb6adb80864bce9a5ac2bda526de365dfdcff6e249b676caf829e5aa08",  // short hash
		"0:e2acfdb6adb80864bce9a5ac2bda526de365dfdcff6e249b676caf829e5aa08z", // bad hex
		"5:e2acfdb6adb80864bce9a5ac2bda526de365dfdcff6e249b676caf829e5aa089", // unknown workchain
		"0xe2acfdb6adb80864bce9a5ac2bda526de365dfdcff6e249b676caf829e5aa089", // not a ton address
		"TJYeasTPa6gpEEfYRMNstMQxwuDq5UAqDy",                                 // tron
	} {
		require.False(t, ValidateAddress(addr), addr)
	}
}
