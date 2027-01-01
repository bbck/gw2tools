# gw2tools

A collection of tools I find useful for the game Guild Wars 2.

## Tools

- Guaranteed wardrobe unlock TP tracking
- Black Lion weapon set cost and completion
- Miniature Claim Ticket value and unlocks
- World vs World matchups

## Running

You need [mise](https://mise.jdx.dev) and a [GW2 API key](https://account.arena.net/applications) with the `account`, `unlocks`, `tradingpost`, and `wvw` permissions.

```sh
mise install
mise run build
./bin/gw2tools seed
GW2_API_KEY=your-key ./bin/gw2tools serve
```

Use `GW2TOOLS_WVW_REGION=eu` for WvW EU matchups.

## Credits

- Guaranteed wardrobe unlock data comes from immortius' [Wardrobe Unlock Analyser](https://github.com/immortius/gw2-wardrobe-unlock)
- Current [Black Lion Chest](https://wiki.guildwars2.com/wiki/Black_Lion_Chest) contents and [Miniature Claim Ticket](https://wiki.guildwars2.com/wiki/Black_Lion_Miniature_Claim_Ticket) minis and costs come from the [Guild Wars 2 Wiki](https://wiki.guildwars2.com)
