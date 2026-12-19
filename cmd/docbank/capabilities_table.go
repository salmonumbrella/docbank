package main

import "slices"

const (
	capDaemon     = "daemon"
	capRepository = "backup_repository"
	capProfile    = "processing_profile"
	capRemote     = "remote"

	capVault        = "vault"
	capFile         = "local_file"
	capRemoteDaemon = "remote_daemon"
	capAgent        = "agent_config"
	capProcess      = "daemon_process"
	capConfig       = "docbank_config"
	capService      = "external_service"
)

type commandEffect struct {
	operation   string
	targets     []string
	destructive bool
	requires    []string
	extraExits  []int
}

func (e commandEffect) needing(requirements ...string) commandEffect {
	e.requires = requirements
	return e
}

func (e commandEffect) withExits(codes ...int) commandEffect {
	e.extraExits = codes
	return e
}

// Mirror commandExitCode conservatively for every route to the daemon.
func (e commandEffect) exitCodes() []int {
	codes := []int{exitSuccess, exitGeneral, exitUsage}
	if slices.Contains(e.requires, capDaemon) || slices.Contains(e.targets, capRemoteDaemon) {
		codes = append(codes, exitNotFound, exitStale, exitBusy, exitIntegrity)
	}
	if slices.Contains(e.requires, capRepository) {
		codes = append(codes, exitClaim)
	}
	codes = append(codes, e.extraExits...)
	slices.Sort(codes)
	return slices.Compact(codes)
}

func writesTo(targets ...string) commandEffect {
	return commandEffect{operation: "write", targets: targets}
}

func irreversible(targets ...string) commandEffect {
	e := writesTo(targets...)
	e.destructive = true
	return e
}

// Effects cover every flag combination. Requirements describe the ordinary
// invocation. Incidental daemon auto-start is implicit in capDaemon. Review
// the effect whenever a command or one of its flags changes behavior.
var (
	metadataOnly    = commandEffect{operation: "introspect"}
	localRead       = commandEffect{operation: "read"}
	daemonRead      = localRead.needing(capDaemon)
	vaultWrite      = writesTo(capVault).needing(capDaemon)
	permanentWrite  = irreversible(capVault).needing(capDaemon)
	saveFile        = commandEffect{operation: "read", targets: []string{capFile}}
	replaceFile     = commandEffect{operation: "read", targets: []string{capFile}, destructive: true}
	downloadFile    = replaceFile.needing(capDaemon)
	repositoryWrite = irreversible(capRepository).needing(capDaemon, capRepository)
	serveVault      = irreversible(capProcess, capVault, capFile, capRepository, capConfig, capService).withExits(exitBusy, exitIntegrity)
	setupModels     = irreversible(capVault, capConfig, capFile, capService, capProcess).needing(capDaemon)
	checkArchive    = localRead.withExits(exitStale, exitBusy, exitIntegrity)
)

var commandEffects = map[string]commandEffect{
	"docbank agent setup":           irreversible(capAgent),
	"docbank audit enable":          permanentWrite,
	"docbank audit history":         daemonRead,
	"docbank audit status":          daemonRead,
	"docbank audit verify":          daemonRead,
	"docbank backup claim":          repositoryWrite,
	"docbank backup create":         repositoryWrite,
	"docbank backup forget":         repositoryWrite,
	"docbank backup init":           writesTo(capRepository).needing(capDaemon, capRepository),
	"docbank backup list":           daemonRead.needing(capDaemon, capRepository),
	"docbank backup prune":          repositoryWrite,
	"docbank backup restore":        irreversible(capRepository, capFile, capVault).needing(capDaemon, capRepository),
	"docbank backup schedule reset": vaultWrite,
	"docbank backup schedule set":   vaultWrite,
	"docbank backup schedule show":  daemonRead,
	// Even verification can break a repository lock with --force-unlock.
	"docbank backup verify":                       repositoryWrite,
	"docbank bates export download":               downloadFile,
	"docbank bates export history":                daemonRead,
	"docbank bates export run":                    permanentWrite,
	"docbank bates export status":                 daemonRead,
	"docbank bates namespaces":                    permanentWrite,
	"docbank bates plan":                          daemonRead,
	"docbank bates reserve":                       permanentWrite,
	"docbank bates show":                          daemonRead,
	"docbank cards approve":                       vaultWrite,
	"docbank cards check":                         vaultWrite,
	"docbank cards match":                         daemonRead,
	"docbank changes":                             daemonRead,
	"docbank cli capabilities":                    metadataOnly,
	"docbank cli search":                          metadataOnly,
	"docbank completion bash":                     metadataOnly,
	"docbank completion fish":                     metadataOnly,
	"docbank completion powershell":               metadataOnly,
	"docbank completion zsh":                      metadataOnly,
	"docbank daemon restart":                      serveVault,
	"docbank daemon run":                          serveVault,
	"docbank daemon start":                        serveVault,
	"docbank daemon status":                       localRead,
	"docbank daemon stop":                         writesTo(capProcess).withExits(exitBusy),
	"docbank demo":                                irreversible(capVault, capFile, capProcess).needing(capDaemon),
	"docbank document add":                        vaultWrite,
	"docbank document cat":                        daemonRead,
	"docbank document dates":                      daemonRead,
	"docbank document edit":                       writesTo(capVault, capFile).needing(capDaemon),
	"docbank document effective":                  vaultWrite,
	"docbank document get":                        downloadFile,
	"docbank document list":                       daemonRead,
	"docbank document mkdir":                      vaultWrite,
	"docbank document move":                       vaultWrite,
	"docbank document move batch":                 vaultWrite,
	"docbank document people":                     daemonRead,
	"docbank document provenance":                 daemonRead,
	"docbank document put":                        vaultWrite,
	"docbank document refs":                       daemonRead,
	"docbank document remove":                     vaultWrite,
	"docbank document restore":                    vaultWrite,
	"docbank document revert":                     vaultWrite,
	"docbank document stat":                       daemonRead,
	"docbank document supersede":                  vaultWrite,
	"docbank document tree":                       daemonRead,
	"docbank document validity":                   daemonRead,
	"docbank document versions cat":               daemonRead,
	"docbank document versions list":              daemonRead,
	"docbank document versions prune":             permanentWrite,
	"docbank document versions show":              daemonRead,
	"docbank email documents relations":           daemonRead,
	"docbank email documents release":             permanentWrite,
	"docbank email documents show":                daemonRead,
	"docbank email mailbox cancel":                vaultWrite,
	"docbank email mailbox continue":              vaultWrite,
	"docbank email mailbox import":                vaultWrite,
	"docbank email mailbox receipts":              daemonRead,
	"docbank email mailbox register":              vaultWrite,
	"docbank email mailbox resume":                vaultWrite,
	"docbank email mailbox status":                daemonRead,
	"docbank email mailbox transfer":              vaultWrite,
	"docbank email mailbox watch":                 daemonRead,
	"docbank email pdf":                           downloadFile,
	"docbank export cancel":                       permanentWrite,
	"docbank export download":                     downloadFile,
	"docbank export preview":                      vaultWrite,
	"docbank export problems":                     daemonRead,
	"docbank export release":                      permanentWrite,
	"docbank export show-plan":                    daemonRead,
	"docbank export start":                        vaultWrite,
	"docbank export status":                       daemonRead,
	"docbank formats":                             daemonRead,
	"docbank help":                                metadataOnly,
	"docbank internal-email-pdf-worker":           irreversible(capFile),
	"docbank internal-pdfstamp-worker":            irreversible(capFile),
	"docbank jobs":                                daemonRead,
	"docbank jobs cancel":                         permanentWrite,
	"docbank jobs concurrency":                    vaultWrite,
	"docbank jobs pause":                          vaultWrite,
	"docbank jobs resume":                         vaultWrite,
	"docbank jobs show":                           daemonRead,
	"docbank kata cite":                           irreversible(capService).needing(capDaemon, capRemote),
	"docbank kata context":                        daemonRead.needing(capDaemon, capRemote),
	"docbank labels lookup":                       daemonRead,
	"docbank mcp":                                 irreversible(capVault, capFile, capService, capProcess).withExits(exitNotFound, exitStale, exitBusy, exitIntegrity),
	"docbank mcp config":                          localRead,
	"docbank media acquisition-plan":              daemonRead,
	"docbank media consent grant":                 vaultWrite,
	"docbank media consent revoke":                vaultWrite,
	"docbank media import-artifact":               permanentWrite,
	"docbank media list":                          daemonRead,
	"docbank media occurrences declare":           permanentWrite,
	"docbank media occurrences list":              daemonRead,
	"docbank media occurrences revoke":            permanentWrite,
	"docbank media operation":                     daemonRead,
	"docbank media origins":                       daemonRead,
	"docbank media retry":                         irreversible(capVault, capService).needing(capDaemon),
	"docbank media status":                        daemonRead,
	"docbank media submit":                        irreversible(capVault, capService).needing(capDaemon),
	"docbank media transcript":                    daemonRead,
	"docbank miss-log delete":                     permanentWrite,
	"docbank miss-log export":                     saveFile.needing(capDaemon),
	"docbank miss-log label":                      vaultWrite,
	"docbank miss-log list":                       daemonRead,
	"docbank miss-log purge":                      permanentWrite,
	"docbank openapi":                             metadataOnly,
	"docbank package export":                      downloadFile,
	"docbank package import":                      permanentWrite,
	"docbank package import cancel":               permanentWrite,
	"docbank package import status":               daemonRead,
	"docbank package list":                        daemonRead,
	"docbank package members":                     daemonRead,
	"docbank package preflight":                   vaultWrite,
	"docbank package record":                      daemonRead,
	"docbank package show":                        daemonRead,
	"docbank people create":                       vaultWrite,
	"docbank people list":                         daemonRead,
	"docbank people merge":                        permanentWrite,
	"docbank people rename":                       vaultWrite,
	"docbank people retire":                       permanentWrite,
	"docbank people show":                         daemonRead,
	"docbank people split":                        vaultWrite,
	"docbank photos albums add":                   vaultWrite,
	"docbank photos albums cover":                 vaultWrite,
	"docbank photos albums create":                vaultWrite,
	"docbank photos albums delete":                permanentWrite,
	"docbank photos albums duplicate":             vaultWrite,
	"docbank photos albums list":                  daemonRead,
	"docbank photos albums members":               daemonRead,
	"docbank photos albums remove":                vaultWrite,
	"docbank photos albums rename":                vaultWrite,
	"docbank photos albums show":                  daemonRead,
	"docbank photos albums star":                  vaultWrite,
	"docbank photos assets attach":                vaultWrite,
	"docbank photos assets create":                vaultWrite,
	"docbank photos assets detach":                vaultWrite,
	"docbank photos assets display":               vaultWrite,
	"docbank photos assets exclude":               vaultWrite,
	"docbank photos assets hide":                  vaultWrite,
	"docbank photos assets inspect":               daemonRead,
	"docbank photos assets promote":               vaultWrite,
	"docbank photos assets trash":                 vaultWrite,
	"docbank photos assets unhide":                vaultWrite,
	"docbank photos checkout commit":              vaultWrite,
	"docbank photos checkout create":              writesTo(capVault, capFile).needing(capDaemon),
	"docbank photos checkout estimate":            daemonRead,
	"docbank photos checkout list":                daemonRead,
	"docbank photos checkout rebind":              vaultWrite,
	"docbank photos checkout retire":              permanentWrite,
	"docbank photos checkout scan":                vaultWrite,
	"docbank photos checkout status":              daemonRead,
	"docbank photos faces create":                 vaultWrite,
	"docbank photos faces dismiss":                vaultWrite,
	"docbank photos faces key":                    vaultWrite,
	"docbank photos faces list":                   daemonRead,
	"docbank photos faces name":                   vaultWrite,
	"docbank photos faces reject":                 vaultWrite,
	"docbank photos faces retract":                vaultWrite,
	"docbank photos faces undo":                   vaultWrite,
	"docbank photos faces withdraw-rejection":     vaultWrite,
	"docbank photos hidden change":                permanentWrite,
	"docbank photos hidden disable":               permanentWrite,
	"docbank photos hidden lock":                  permanentWrite,
	"docbank photos hidden reset":                 permanentWrite,
	"docbank photos hidden setup":                 vaultWrite,
	"docbank photos hidden state":                 daemonRead,
	"docbank photos import":                       vaultWrite,
	"docbank photos settings reset":               vaultWrite,
	"docbank photos settings set":                 vaultWrite,
	"docbank photos settings show":                daemonRead,
	"docbank photos timeline":                     daemonRead,
	"docbank processing build":                    irreversible(capVault, capService).needing(capDaemon, capProfile),
	"docbank processing consent-watch-embeddings": permanentWrite.needing(capDaemon, capProfile),
	"docbank processing coverage":                 daemonRead,
	"docbank processing faces":                    setupModels,
	"docbank processing local":                    setupModels,
	"docbank processing plan":                     daemonRead.needing(capDaemon, capProfile),
	"docbank processing probe":                    irreversible(capFile, capService).needing(capProfile, capRemote),
	"docbank processing profiles":                 daemonRead,
	"docbank processing status":                   daemonRead,
	"docbank processing vision-fingerprints":      metadataOnly,
	"docbank provider access":                     localRead.needing(capRemote),
	"docbank provider configure":                  irreversible(capConfig),
	"docbank provider list":                       localRead,
	"docbank provider vaults":                     localRead.needing(capRemote),
	"docbank push":                                writesTo(capRemoteDaemon).needing(capRemote),
	"docbank redaction package":                   saveFile.needing(capDaemon),
	"docbank redaction package verify":            checkArchive,
	"docbank redaction prepare":                   daemonRead,
	// --allocation also publishes a retained numbered artifact.
	"docbank redaction render":  irreversible(capVault, capFile).needing(capDaemon),
	"docbank redaction reserve": permanentWrite,
	"docbank redaction resolve": daemonRead,
	"docbank redaction verify":  checkArchive,
	"docbank rendition get":     daemonRead,
	"docbank rendition window":  daemonRead,
	"docbank report create":     irreversible(capVault, capFile).needing(capDaemon),
	"docbank report csv":        replaceFile,
	"docbank report dates":      daemonRead,
	"docbank report download":   downloadFile,
	"docbank report history":    daemonRead,
	"docbank report release":    permanentWrite,
	"docbank report revise":     irreversible(capVault, capFile).needing(capDaemon),
	"docbank report show":       daemonRead,
	"docbank report verify":     localRead,
	// Empty searches can record private miss receipts.
	"docbank search":              vaultWrite,
	"docbank storage add":         vaultWrite,
	"docbank storage detach":      permanentWrite,
	"docbank storage evacuate":    permanentWrite,
	"docbank storage list":        daemonRead,
	"docbank storage pack":        permanentWrite,
	"docbank storage place":       vaultWrite,
	"docbank storage repack":      permanentWrite,
	"docbank storage repair":      permanentWrite,
	"docbank storage salvage":     permanentWrite,
	"docbank storage status":      daemonRead,
	"docbank storage unregister":  permanentWrite,
	"docbank tag assign":          vaultWrite,
	"docbank tag create":          vaultWrite,
	"docbank tag delete":          permanentWrite,
	"docbank tag list":            daemonRead,
	"docbank tag nodes":           daemonRead,
	"docbank tag rename":          vaultWrite,
	"docbank tag show":            daemonRead,
	"docbank tag unassign":        vaultWrite,
	"docbank transfer verify":     localRead.withExits(exitIntegrity),
	"docbank trash empty":         permanentWrite,
	"docbank trash list":          daemonRead,
	"docbank tui":                 irreversible(capVault, capFile, capService).needing(capDaemon),
	"docbank update":              irreversible(capFile, capProcess).needing(capRemote).withExits(exitBusy, exitIntegrity),
	"docbank vault gc":            permanentWrite,
	"docbank vault info":          daemonRead,
	"docbank vault verify":        daemonRead,
	"docbank version":             metadataOnly,
	"docbank watch list":          daemonRead,
	"docbank web":                 irreversible(capVault, capFile, capConfig, capProcess, capService, capRepository, capRemoteDaemon).needing(capDaemon),
	"docbank web sessions":        daemonRead,
	"docbank web sessions revoke": permanentWrite,
}
