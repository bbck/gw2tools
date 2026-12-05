-- Minis sold for Black Lion Miniature Claim Tickets (catalogue, replaced by
-- `gw2tools seed`), from the wiki's vendor list.

CREATE TABLE ticket_minis (
    kind    TEXT    NOT NULL DEFAULT 'mini' CHECK (kind = 'mini'),
    mini_id INTEGER NOT NULL PRIMARY KEY,
    -- The tradeable item the vendor gives; NULL if it can't be sold.
    item_id INTEGER REFERENCES items (id),
    cost    INTEGER NOT NULL CHECK (cost > 0), -- in tickets
    FOREIGN KEY (kind, mini_id) REFERENCES skins (kind, id)
) WITHOUT ROWID;
