package main

import (
	"fmt"
	"github.com/spf13/cobra"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
)

var contactArchive, contactUID, contactDisplay, contactSurviving string
var contactRetired []string

var contactMutationHelp = map[string]struct{ short, long, example string }{
	"link": {"Link a Msgvault contact to a person", `Link the person to a Msgvault contact by archive ID and vCard UID. Pass the
revision from people show; the result's person_revision is the next
--revision. A UID another person holds as unlinked moves here, and the result
names that person in relinked_from. A UID current on another person, or
retired by an alias, returns person_identity_conflict. --display-name is an
optional label for reviewers; Docbank never matches on it. Output: JSON.`,
		`  docbank people link <person-id> --archive archive-a1 --uid urn:uuid:contact-1 --revision 3`},
	"unlink": {"Unlink a Msgvault contact from a person", `Withdraw the person's current link. The UID stays on the person as unlinked,
so resolve-external no longer finds it and another person can link it. A UID
that is not current returns not_found; retired UIDs keep forwarding. Pass the
revision from people show. Output: JSON.`,
		`  docbank people unlink <person-id> --archive archive-a1 --uid urn:uuid:contact-1 --revision 4`},
}

func contactMutation(state string) *cobra.Command {
	help := contactMutationHelp[state]
	command := &cobra.Command{Use: state + " <person-id>", Args: cobra.ExactArgs(1), Short: help.short, Long: help.long, Example: help.example, RunE: func(cmd *cobra.Command, args []string) error {
		if err := requirePeopleRevision(); err != nil {
			return err
		}
		c, err := daemonconn.Ensure(cmd.Context())
		if err != nil {
			return err
		}
		uidState := "current"
		if state == "unlink" {
			uidState = "unlinked"
		}
		result, err := c.PutPersonExternalIdentity(cmd.Context(), args[0], peopleRevision, api.ExternalIdentityRequest{System: "msgvault", ArchiveID: contactArchive, UID: contactUID, UIDState: uidState, DisplayNameSnapshot: contactDisplay})
		if err != nil {
			return err
		}
		return writeCLIJSON(cmd.OutOrStdout(), result)
	}}
	command.Flags().StringVar(&contactArchive, "archive", "", "archive ID from Msgvault")
	command.Flags().StringVar(&contactUID, "uid", "", "contact vCard UID")
	if state == "link" {
		command.Flags().StringVar(&contactDisplay, "display-name", "", "optional contact name kept with the link")
	}
	_ = command.MarkFlagRequired("archive")
	_ = command.MarkFlagRequired("uid")
	return command
}

func init() {
	link, unlink := contactMutation("link"), contactMutation("unlink")
	for _, command := range []*cobra.Command{link, unlink} {
		command.Flags().Int64Var(&peopleRevision, "revision", 0, "expected person revision")
		_ = command.MarkFlagRequired("revision")
	}
	resolve := &cobra.Command{Use: "resolve-external", Args: cobra.NoArgs, Short: "Find the person linked to a Msgvault contact", Long: `Look up the person currently linked to a contact. Recorded aliases and
person merges are followed; forwarded is true when an alias led to
resolved_uid. A UID never linked, or unlinked, returns not_found.
Output: JSON.`, Example: `  docbank people resolve-external --archive archive-a1 --uid urn:uuid:contact-1`, RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := daemonconn.Ensure(cmd.Context())
		if err != nil {
			return err
		}
		result, err := c.ResolveExternalPerson(cmd.Context(), "msgvault", contactArchive, contactUID)
		if err != nil {
			return err
		}
		return writeCLIJSON(cmd.OutOrStdout(), result)
	}}
	resolve.Flags().StringVar(&contactArchive, "archive", "", "archive ID from Msgvault")
	resolve.Flags().StringVar(&contactUID, "uid", "", "contact vCard UID")
	_ = resolve.MarkFlagRequired("archive")
	_ = resolve.MarkFlagRequired("uid")
	aliases := &cobra.Command{Use: "record-aliases", Args: cobra.NoArgs, Short: "Record a Msgvault contact merge", Long: `Record that Msgvault merged contacts: each --retired UID now resolves to
--surviving. A retired UID that was current on a person becomes retired, so
two people linked to the merged contacts can then be combined with people
merge. Record only merges Msgvault already made: a new survivor retargets an
alias, but aliases cannot be removed and retired UIDs cannot be revived.
Output: JSON with the request, retired_links (current person and revision
for each sent UID that is retired; rerun to read them again), and
surviving_person_id. When that is missing, no one holds the survivor: link it
with people link.`, Example: `  docbank people record-aliases --archive archive-a1 --surviving urn:uuid:contact-1 --retired urn:uuid:contact-2`, RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := daemonconn.Ensure(cmd.Context())
		if err != nil {
			return err
		}
		result, err := c.RecordExternalAliases(cmd.Context(), api.ExternalAliasRequest{System: "msgvault", ArchiveID: contactArchive, SurvivingUID: contactSurviving, RetiredUIDs: contactRetired})
		if err != nil {
			return err
		}
		if result.SurvivingPersonID == "" && len(result.RetiredLinks) > 0 {
			if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "Contact no longer resolves. Link the surviving UID to the person you choose using the revision in retired_links."); err != nil {
				return fmt.Errorf("writing contact recovery hint: %w", err)
			}
		}
		return writeCLIJSON(cmd.OutOrStdout(), result)
	}}
	aliases.Flags().StringVar(&contactArchive, "archive", "", "archive ID from Msgvault")
	aliases.Flags().StringVar(&contactSurviving, "surviving", "", "vCard UID Msgvault kept")
	aliases.Flags().StringArrayVar(&contactRetired, "retired", nil, "vCard UID Msgvault merged away; repeat for each")
	_ = aliases.MarkFlagRequired("archive")
	_ = aliases.MarkFlagRequired("surviving")
	_ = aliases.MarkFlagRequired("retired")
	peopleCmd.AddCommand(link, unlink, resolve, aliases)
}
