package cli

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/lifecycle"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/fatih/color"
	"github.com/spf13/cobra"
)

type toolchainListRemoteEntry struct {
	Channel       string   `json:"channel"`
	Latest        string   `json:"latest,omitempty"`
	Versions      []string `json:"versions"`
	Error         string   `json:"error,omitempty"`
	PlatformAware bool     `json:"-"`
}

type toolchainListRemoteResult struct {
	Target   string                     `json:"target"`
	Channels []toolchainListRemoteEntry `json:"channels"`
}

type platformVersionsEntry struct {
	Target   string   `json:"target"`
	Versions []string `json:"versions"`
}

type toolchainListRemoteAllPlatformsEntry struct {
	Channel   string                  `json:"channel"`
	Latest    string                  `json:"latest,omitempty"`
	Platforms []platformVersionsEntry `json:"platforms,omitempty"`
	Error     string                  `json:"error,omitempty"`
}

type toolchainListRemoteAllPlatformsResult struct {
	AllPlatforms bool                                   `json:"all_platforms"`
	Channels     []toolchainListRemoteAllPlatformsEntry `json:"channels"`
}

type listRemoteCmd struct {
	app          *app
	channel      string
	target       string
	allPlatforms bool
	limit        int
}

func (c *listRemoteCmd) command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list-remote",
		Short: i18n.T("ToolchainListRemoteShort", nil),
		Long:  i18n.T("ToolchainListRemoteLong", nil),
		Args:  cobra.NoArgs,
		RunE:  c.run,
	}
	cmd.Flags().StringVar(&c.channel, "channel", "all", i18n.T("ListRemoteFlagChannel", nil))
	cmd.Flags().StringVarP(&c.target, "target", "t", "", i18n.T("ListRemoteFlagTarget", nil))
	cmd.Flags().BoolVar(&c.allPlatforms, "all-platforms", false, i18n.T("ListRemoteFlagAllPlatforms", nil))
	cmd.Flags().IntVar(&c.limit, "limit", 0, i18n.T("ListRemoteFlagLimit", nil))
	cmd.MarkFlagsMutuallyExclusive("target", "all-platforms")
	return cmd
}

func (c *listRemoteCmd) run(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()

	channel, allChannels, err := parseListRemoteChannel(c.channel)
	if err != nil {
		return err
	}

	d, err := lifecycle.OpenDistribution(c.app.lifecycleOptions())
	if err != nil {
		return err
	}

	if c.allPlatforms {
		return c.runAllPlatforms(ctx, cmd, d.Source, channel, allChannels)
	}
	return c.runSingle(ctx, cmd, d, channel, allChannels)
}

func parseListRemoteChannel(raw string) (toolchain.Channel, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.EqualFold(trimmed, "all") {
		return toolchain.UnknownChannel, true, nil
	}
	if ch, ok := toolchain.ParseChannel(trimmed); ok {
		return ch, false, nil
	}
	return toolchain.UnknownChannel, false, errors.New(i18n.T("ListRemoteUnknownChannelFlag", i18n.MsgData{"Value": raw}))
}

func (c *listRemoteCmd) runSingle(ctx context.Context, cmd *cobra.Command, d *lifecycle.Distribution, channel toolchain.Channel, allChannels bool) error {
	tuple, err := d.TargetTuple(c.target)
	if err != nil {
		return err
	}

	result := toolchainListRemoteResult{
		Target:   tuple,
		Channels: []toolchainListRemoteEntry{},
	}

	for _, ch := range toolchain.AllChannels() {
		if !allChannels && channel != ch {
			continue
		}
		spec, _ := ch.Spec()
		entry, chErr := c.channelEntry(ctx, d.Source, ch, tuple)
		if chErr != nil {
			if allChannels && spec.OptionalInAll && errors.Is(chErr, dist.ErrManifestChannelMissing) {
				continue
			}
			if !allChannels && spec.SplitManifest != "" {
				return chErr
			}
		}
		result.Channels = append(result.Channels, entry)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	return c.app.output.renderTo(cmdOut(cmd), result)
}

func (c *listRemoteCmd) channelEntry(ctx context.Context, source *dist.Source, ch toolchain.Channel, tuple string) (toolchainListRemoteEntry, error) {
	entry := toolchainListRemoteEntry{
		Channel:       ch.String(),
		Versions:      []string{},
		PlatformAware: true,
	}
	latest, versions, err := source.ChannelVersions(ctx, ch, tuple)
	if err != nil {
		entry.Error = err.Error()
		return entry, err
	}
	if c.limit > 0 && len(versions) > c.limit {
		versions = versions[:c.limit]
	}
	entry.Latest = latest
	entry.Versions = versions
	return entry, nil
}

func (c *listRemoteCmd) runAllPlatforms(ctx context.Context, cmd *cobra.Command, source *dist.Source, channel toolchain.Channel, allChannels bool) error {
	result := toolchainListRemoteAllPlatformsResult{
		AllPlatforms: true,
		Channels:     []toolchainListRemoteAllPlatformsEntry{},
	}

	for _, ch := range toolchain.AllChannels() {
		if !allChannels && channel != ch {
			continue
		}
		spec, _ := ch.Spec()
		entry, chErr := c.allPlatformsEntry(ctx, source, ch)
		if chErr != nil {
			if allChannels && spec.OptionalInAll && errors.Is(chErr, dist.ErrManifestChannelMissing) {
				continue
			}
			if !allChannels && spec.SplitManifest != "" {
				return chErr
			}
		}
		result.Channels = append(result.Channels, entry)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	return c.app.output.renderTo(cmdOut(cmd), result)
}

func (c *listRemoteCmd) allPlatformsEntry(ctx context.Context, source *dist.Source, ch toolchain.Channel) (toolchainListRemoteAllPlatformsEntry, error) {
	entry := toolchainListRemoteAllPlatformsEntry{Channel: ch.String()}
	latest, grouped, err := source.ChannelVersionsByTuple(ctx, ch)
	if err != nil {
		entry.Error = err.Error()
		return entry, err
	}
	entry.Latest = latest
	keys := make([]string, 0, len(grouped))
	for key := range grouped {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		versions := grouped[key]
		if c.limit > 0 && len(versions) > c.limit {
			versions = versions[:c.limit]
		}
		entry.Platforms = append(entry.Platforms, platformVersionsEntry{Target: key, Versions: versions})
	}
	return entry, nil
}

func (r toolchainListRemoteResult) Text() string {
	var b strings.Builder
	for i, e := range r.Channels {
		if i > 0 {
			b.WriteByte('\n')
		}
		writeSingleChannelHeader(&b, e, r.Target)
		writeSingleChannelBody(&b, e, r.Target)
	}
	if len(r.Channels) > 0 {
		b.WriteByte('\n')
		b.WriteString(i18n.T("ListRemoteHint", nil))
		b.WriteByte('\n')
	}
	return b.String()
}

func writeSingleChannelHeader(b *strings.Builder, e toolchainListRemoteEntry, tuple string) {
	withPlatform := e.PlatformAware && e.Latest != ""
	switch {
	case withPlatform:
		fmt.Fprintln(b, i18n.T("ListRemoteChannelHeaderTarget", i18n.MsgData{
			"Channel": e.Channel,
			"Latest":  e.Latest,
			"Target":  tuple,
		}))
	case e.Latest != "":
		fmt.Fprintln(b, i18n.T("ListRemoteChannelHeaderWithLatest", i18n.MsgData{
			"Channel": e.Channel,
			"Latest":  e.Latest,
		}))
	default:
		fmt.Fprintln(b, i18n.T("ListRemoteChannelHeader", i18n.MsgData{"Channel": e.Channel}))
	}
}

func writeSingleChannelBody(b *strings.Builder, e toolchainListRemoteEntry, tuple string) {
	if e.Error != "" {
		fmt.Fprintln(b, "  "+color.YellowString("(%s)", e.Error))
		return
	}
	if len(e.Versions) == 0 {
		fmt.Fprintln(b, "  "+color.YellowString("%s", i18n.T("ListRemoteNoVersionsForTarget", i18n.MsgData{
			"Target": tuple,
		})))
		return
	}
	writeVersionLines(b, e.Versions, e.Latest, "  ")
}

func (r toolchainListRemoteAllPlatformsResult) Text() string {
	var b strings.Builder
	for i, e := range r.Channels {
		if i > 0 {
			b.WriteByte('\n')
		}
		writeAllPlatformsChannelHeader(&b, e)
		writeAllPlatformsChannelBody(&b, e)
	}
	if len(r.Channels) > 0 {
		b.WriteByte('\n')
		b.WriteString(i18n.T("ListRemoteHintAllPlatforms", nil))
		b.WriteByte('\n')
	}
	return b.String()
}

func writeAllPlatformsChannelHeader(b *strings.Builder, e toolchainListRemoteAllPlatformsEntry) {
	if e.Latest != "" {
		fmt.Fprintln(b, i18n.T("ListRemoteChannelHeaderWithLatest", i18n.MsgData{
			"Channel": e.Channel,
			"Latest":  e.Latest,
		}))
		return
	}
	fmt.Fprintln(b, i18n.T("ListRemoteChannelHeader", i18n.MsgData{"Channel": e.Channel}))
}

func writeAllPlatformsChannelBody(b *strings.Builder, e toolchainListRemoteAllPlatformsEntry) {
	if e.Error != "" {
		fmt.Fprintln(b, "  "+color.YellowString("(%s)", e.Error))
		return
	}
	for _, p := range e.Platforms {
		fmt.Fprintf(b, "  %s\n", p.Target)
		writeVersionLines(b, p.Versions, e.Latest, "    ")
	}
}

func writeVersionLines(b *strings.Builder, versions []string, latest, indent string) {
	for _, v := range versions {
		if v == latest {
			fmt.Fprintf(b, "%s%s\n", indent, color.GreenString("%s *", v))
			continue
		}
		fmt.Fprintf(b, "%s%s\n", indent, v)
	}
}
