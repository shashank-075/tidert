"""The benchmark agent built the usual way with LangGraph.

A FastAPI server, a LangGraph ReAct agent, a checkpointer so that a
conversation survives a restart (TideRT keeps its sessions too), and one HTTP
tool. The model is the same mock as for TideRT.

Storage follows LangGraph's own guidance:

- LANGGRAPH_PG_DSN set: AsyncPostgresSaver over a psycopg connection pool,
  the production setup. Run several uvicorn workers.
- otherwise: AsyncSqliteSaver on LANGGRAPH_DB, the single-process setup.

    uvicorn server:app --host 127.0.0.1 --port 8200 --workers 8
    python server.py setup    # create the Postgres tables once, before the workers
"""

import asyncio
import os
import sys
from contextlib import asynccontextmanager

import httpx
from fastapi import FastAPI
from langchain_core.tools import tool
from langchain_openai import ChatOpenAI
from langgraph.prebuilt import create_react_agent
from pydantic import BaseModel

MOCK = os.environ.get("MOCK_URL", "http://127.0.0.1:9101")
DB = os.environ.get("LANGGRAPH_DB", "langgraph-bench.db")
PG = os.environ.get("LANGGRAPH_PG_DSN", "")
POOL = int(os.environ.get("LANGGRAPH_PG_POOL", "20"))

http = httpx.AsyncClient(timeout=30)


@tool
async def lookup(url: str) -> str:
    """Fetch a URL and return its body. Use it to check stock and prices."""
    r = await http.get(url)
    return r.text


model = ChatOpenAI(model="mock", base_url=MOCK + "/v1", api_key="bench", streaming=True)
PROMPT = "You are a shop assistant. Check stock with the lookup tool before you answer."
state = {}


def pg_pool():
    from psycopg.rows import dict_row
    from psycopg_pool import AsyncConnectionPool

    return AsyncConnectionPool(
        conninfo=PG,
        max_size=POOL,
        open=False,
        kwargs={"autocommit": True, "prepare_threshold": 0, "row_factory": dict_row},
    )


@asynccontextmanager
async def lifespan(_: FastAPI):
    if PG:
        from langgraph.checkpoint.postgres.aio import AsyncPostgresSaver

        pool = pg_pool()
        await pool.open()
        state["agent"] = create_react_agent(model, [lookup], prompt=PROMPT, checkpointer=AsyncPostgresSaver(pool))
        yield
        await pool.close()
        return
    from langgraph.checkpoint.sqlite.aio import AsyncSqliteSaver

    async with AsyncSqliteSaver.from_conn_string(DB) as saver:
        state["agent"] = create_react_agent(model, [lookup], prompt=PROMPT, checkpointer=saver)
        yield


app = FastAPI(lifespan=lifespan)


class Turn(BaseModel):
    message: str


@app.post("/threads/{thread_id}/turn")
async def turn(thread_id: str, body: Turn):
    out = await state["agent"].ainvoke(
        {"messages": [("user", body.message)]},
        {"configurable": {"thread_id": thread_id}},
    )
    return {"reply": out["messages"][-1].content}


@app.get("/ready")
async def ready():
    return {"ok": True}


async def setup():
    from langgraph.checkpoint.postgres.aio import AsyncPostgresSaver

    pool = pg_pool()
    await pool.open()
    await AsyncPostgresSaver(pool).setup()
    await pool.close()


if __name__ == "__main__" and sys.argv[1:] == ["setup"]:
    asyncio.run(setup())
