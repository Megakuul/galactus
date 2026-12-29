package core

// SessionRoom is what can be done by hand about the space a session takes, and
// what each frees (decision D195).
type SessionRoom struct {
	SessionID string       `json:"session_id"`
	State     SessionState `json:"state"`
	// CleanBytes are caches and temporary files, AssetBytes pictures, sounds
	// and models git ignores.
	CleanBytes int64 `json:"clean_bytes"`
	AssetBytes int64 `json:"asset_bytes"`
	// PackBytes is what the files take, ArchiveBytes about what they will.
	PackBytes    int64 `json:"pack_bytes"`
	ArchiveBytes int64 `json:"archive_bytes"`
	// Shared: another session works in the same files, so only its own can be packed.
	Shared bool `json:"shared,omitempty"`
	// Pack is how far packing is, "" for a session that is not packed.
	Pack PackState `json:"pack,omitempty"`
	// PackError is why the last attempt to pack or start it ended.
	PackError string `json:"pack_error,omitempty"`
}

type PackState string

const (
	PackNone      PackState = ""
	PackPacking   PackState = "packing"
	PackPartly    PackState = "partly" // interrupted; packing goes on or it is started again
	PackPacked    PackState = "packed"
	PackUnpacking PackState = "unpacking"
)

// StorageAction is what can be done with the files of a session.
type StorageAction string

const (
	StorageClean  StorageAction = "clean"  // delete caches and temporary files
	StorageAsset  StorageAction = "assets" // delete generated assets
	StoragePack   StorageAction = "pack"   // stop it and pack it into an archive
	StorageUnpack StorageAction = "start"  // unpack it and let it continue
)
