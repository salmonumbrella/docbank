package main

import (
	"github.com/spf13/cobra"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
)

var contactArchive, contactUID, contactDisplay, contactSurviving string
var contactRetired []string

func contactMutation(state string) *cobra.Command {
	command := &cobra.Command{Use: state + " <person-id>", Args: cobra.ExactArgs(1), Short: state + " a contact", RunE: func(cmd *cobra.Command, args []string) error {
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
	command.Flags().StringVar(&contactArchive, "archive", "", "contact archive ID")
	command.Flags().StringVar(&contactUID, "uid", "", "contact vCard UID")
	if state == "link" {
		command.Flags().StringVar(&contactDisplay, "display-name", "", "contact display name")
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
	resolve := &cobra.Command{Use: "resolve-external", Args: cobra.NoArgs, Short: "Resolve a contact", RunE: func(cmd *cobra.Command, _ []string) error {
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
	resolve.Flags().StringVar(&contactArchive, "archive", "", "contact archive ID")
	resolve.Flags().StringVar(&contactUID, "uid", "", "contact vCard UID")
	_ = resolve.MarkFlagRequired("archive")
	_ = resolve.MarkFlagRequired("uid")
	aliases := &cobra.Command{Use: "record-aliases", Args: cobra.NoArgs, Short: "Record merged contact identifiers", RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := daemonconn.Ensure(cmd.Context())
		if err != nil {
			return err
		}
		result, err := c.RecordExternalAliases(cmd.Context(), api.ExternalAliasRequest{System: "msgvault", ArchiveID: contactArchive, SurvivingUID: contactSurviving, RetiredUIDs: contactRetired})
		if err != nil {
			return err
		}
		return writeCLIJSON(cmd.OutOrStdout(), result)
	}}
	aliases.Flags().StringVar(&contactArchive, "archive", "", "contact archive ID")
	aliases.Flags().StringVar(&contactSurviving, "surviving", "", "surviving contact UID")
	aliases.Flags().StringArrayVar(&contactRetired, "retired", nil, "retired contact UID")
	_ = aliases.MarkFlagRequired("archive")
	_ = aliases.MarkFlagRequired("surviving")
	_ = aliases.MarkFlagRequired("retired")
	peopleCmd.AddCommand(link, unlink, resolve, aliases)
}
