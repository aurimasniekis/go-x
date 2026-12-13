| Tool | Class | Operation | Permission | Description |
| ---- | ----- | --------- | ---------- | ----------- |
| `create_note` | write | `POST /notes` | `notes:write` | Create a note |
| `delete_note` | **destructive** | `DELETE /notes/{id}` | `notes:delete` | Delete a note |
| `edit_note` | write | `PATCH /notes/{id}` | - | Change some fields of a note |
| `get_note` | read | `GET /notes/{id}` | `notes:read` | Get a note |
| `list_notes` | read | `GET /notes` | `notes:read` | List notes. Notes newest first, optionally by tag. |
| `update_note` | write | `PUT /notes/{id}` | `notes:write` | Replace a note. Send the ETag you read as if_match. |

Resources:

- `notes://me`: Who you are. The user the token \| acts as.
